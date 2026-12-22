package services

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

const (
	// unschedulableFor is how long a new replica no node can take waits before Velrod calls the deploy failed
	unschedulableFor = time.Minute
	// maxRestarts is how often a new replica may stop before Velrod calls the deploy failed
	maxRestarts = 3
	// unreadableFor is how long the cluster may go unread before Velrod gives up on the deploy
	unreadableFor = time.Minute
	// crashLines is how much of what a crashed replica printed last the log shows
	crashLines = 10
)

// failure says why a rollout won't finish, in a sentence or two for the person to act on.
type failure struct{ reason string }

func (f *failure) Error() string { return f.reason }

// logf writes a line of the release's log.
type logf func(level runlog.Level, format string, args ...any)

// waiter waits for something on the cluster, looking again every poll.
type waiter struct {
	poll time.Duration
	now  func() time.Time
	// stop returns an error once the deploy is cancelled, which ends the wait
	stop func() error
}

// until looks until it's done, or fails with a *failure, or the deploy is stopped or ctx ends. Any other error is
// waited out, as while the tunnel to the cluster dials again, but for unreadableFor at most.
func (w waiter) until(ctx context.Context, look func() (done bool, err error)) error {
	var since time.Time
	for {
		if err := w.stop(); err != nil {
			return err
		}
		done, err := look()
		_, failed := errors.AsType[*failure](err)
		switch {
		case done || failed:
			return err
		case err == nil:
			since = time.Time{}
		case since.IsZero():
			since = w.now()
		case w.now().Sub(since) >= unreadableFor:
			return err
		}
		select {
		case <-ctx.Done():
			return gaveUp(ctx)
		case <-time.After(w.poll):
		}
	}
}

// retry looks until it's done, for within at most, requests that never answer included. What fails is tried again, the
// log saying so once, and is the error in the end.
func (w waiter) retry(ctx context.Context, within time.Duration, log logf, doing string, look func(context.Context) (done bool, err error)) error {
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	var why error
	err := w.until(ctx, func() (bool, error) {
		done, err := look(ctx)
		if err != nil && ctx.Err() != nil {
			// Cut off as its time ran out, which says less than what failed before
			return false, nil
		}
		if err != nil && why == nil {
			log(runlog.Warning, "Velrod couldn't %s, so it tries again: %s", doing, prose.Sentence(err))
		}
		why = err
		return done, nil
	})
	if _, late := errors.AsType[*failure](err); late {
		return cmp.Or(why, err)
	}
	return err
}

// gaveUp is why a deploy whose ctx ended stopped waiting.
func gaveUp(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &failure{"It took longer than Velrod waits for a deploy."}
	}
	return &failure{"Velrod's worker stopped while it deployed."}
}

// podWatch waits for Pods Velrod started, and tells when one won't run: it can't get its image, keeps stopping, runs
// out of memory, can't start, or no node can take it.
type podWatch struct {
	waiter
	clients   kubernetes.Interface
	namespace string
	// memory is the most its container may use, in MiB
	memory int
	log    logf
	// unschedulable is when each Pod first couldn't be placed
	unschedulable map[string]time.Time
	// before is how often each container had restarted before the wait, by restartsKey: how it stopped then says nothing
	// of the release
	before map[string]int32
}

func restartsKey(p *corev1.Pod, c corev1.ContainerStatus) string { return p.Name + "/" + c.Name }

// restartsBefore reads how often each container of the service's replicas has restarted, for a podWatch.
func restartsBefore(ctx context.Context, c kubernetes.Interface, t target) (map[string]int32, error) {
	pods, err := c.CoreV1().Pods(t.namespace).List(ctx, metav1.ListOptions{LabelSelector: serviceLabel + "=" + t.service.String()})
	if err != nil {
		return nil, err
	}
	before := map[string]int32{}
	for _, p := range pods.Items {
		for _, s := range p.Status.ContainerStatuses {
			before[restartsKey(&p, s)] = s.RestartCount
		}
	}
	return before, nil
}

// rollout follows a Deployment until every replica of release number runs its template and is available, as kubectl
// rollout status does, saying how it goes in the log. It gives up early, with a *failure saying why, when a new
// replica won't run.
type rollout struct {
	podWatch
	hostname string
	service  string
	number   int

	// What the log said already of each replica, and of them all
	said     map[string]string
	progress string
}

// wait follows the rollout until it's done, a replica fails it, or ctx ends.
func (r *rollout) wait(ctx context.Context) error {
	r.said = map[string]string{}
	return r.until(ctx, func() (bool, error) { return r.check(ctx) })
}

// check reads the Deployment and its new replicas once, and reports whether the rollout is done.
func (r *rollout) check(ctx context.Context) (bool, error) {
	d, err := r.clients.AppsV1().Deployments(r.namespace).Get(ctx, r.hostname, metav1.GetOptions{})
	if err != nil {
		return false, err
	}
	if d.Generation > d.Status.ObservedGeneration {
		return false, nil
	}
	for _, c := range d.Status.Conditions {
		if c.Type == appsv1.DeploymentProgressing && c.Reason == "ProgressDeadlineExceeded" {
			return false, &failure{"Kubernetes stopped waiting for it: " + prose.EndSentence(c.Message)}
		}
	}
	pods, err := r.clients.CoreV1().Pods(r.namespace).List(ctx, metav1.ListOptions{LabelSelector: serviceLabel + "=" + r.service})
	if err != nil {
		return false, err
	}
	ready := 0
	for i := range pods.Items {
		p := &pods.Items[i]
		if p.Annotations[releaseAnnotation] != strconv.Itoa(r.number) || p.DeletionTimestamp != nil {
			continue
		}
		if err := r.follow(ctx, p); err != nil {
			return false, err
		}
		if podReady(p) {
			ready++
		}
	}
	want := int32(1)
	if d.Spec.Replicas != nil {
		want = *d.Spec.Replicas
	}
	st := d.Status
	// The Deployment counts every replica available, of the releases before too, so the release's own are counted here
	if progress := fmt.Sprintf("%d of %d replicas of v%d ready.", min(ready, int(want)), want, r.number); want > 0 && progress != r.progress {
		r.progress = progress
		r.log(runlog.Info, "%s", progress)
	}
	// As kubectl rollout status has it: every replica updated and available, and none of an older template left
	return st.UpdatedReplicas >= want && st.Replicas <= st.UpdatedReplicas && st.AvailableReplicas >= st.UpdatedReplicas, nil
}

// follow says in the log what changed of a new replica, and returns a *failure when it fails the rollout.
func (r *rollout) follow(ctx context.Context, p *corev1.Pod) error {
	if reason, ok := r.fails(ctx, p); ok {
		return &failure{reason}
	}
	state := kube.Explain(kube.ViewOf(p))
	var line string
	switch ready := podReady(p); {
	case p.Spec.NodeName == "":
		line = p.Name + " is waiting for a node to take it."
	case ready:
		line = p.Name + " is ready on " + p.Spec.NodeName + "."
	case state.Reason != "":
		line = fmt.Sprintf("%s on %s: %s.", p.Name, p.Spec.NodeName, state.Reason)
	default:
		line = p.Name + " is starting on " + p.Spec.NodeName + "."
	}
	if r.said[p.Name] != line {
		r.said[p.Name] = line
		r.log(runlog.Info, "%s", line)
	}
	return nil
}

// fails says why the Pod won't run, if it won't.
func (w *podWatch) fails(ctx context.Context, p *corev1.Pod) (string, bool) {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Reason == corev1.PodReasonUnschedulable {
			since, seen := w.unschedulable[p.Name]
			if !seen {
				if w.unschedulable == nil {
					w.unschedulable = map[string]time.Time{}
				}
				w.unschedulable[p.Name] = w.now()
			} else if w.now().Sub(since) >= unschedulableFor {
				return "No node can take it: " + prose.EndSentence(c.Message), true
			}
		}
	}
	for _, c := range p.Status.ContainerStatuses {
		if waiting := c.State.Waiting; waiting != nil {
			switch waiting.Reason {
			case "ImagePullBackOff", "ErrImagePull":
				// The first try may fail for a moment; the kubelet backs off once it's failed again
				if waiting.Reason == "ImagePullBackOff" || pullRefused(waiting.Message) {
					return "The cluster couldn't pull the image: " + prose.EndSentence(waiting.Message), true
				}
			case "CreateContainerConfigError", "CreateContainerError", "InvalidImageName", "RunContainerError":
				return "Its container couldn't start: " + prose.EndSentence(cmp.Or(waiting.Message, waiting.Reason)), true
			}
		}
		had, old := w.before[restartsKey(p, c)]
		if t := lastStop(c); t != nil && t.Reason == "OOMKilled" && (!old || c.RestartCount > had) {
			return fmt.Sprintf("It ran out of memory at %d MiB, so it was stopped. Give it more memory, or find what it holds onto.", w.memory), true
		}
		if c.RestartCount-had >= maxRestarts {
			return w.crashed(ctx, p, c), true
		}
	}
	return "", false
}

// crashed says how a replica that keeps stopping last stopped, with what it printed last, and what Kubernetes warned
// of it, such as a health check that never passed.
func (w *podWatch) crashed(ctx context.Context, p *corev1.Pod, c corev1.ContainerStatus) string {
	how := fmt.Sprintf("It stopped %d times", c.RestartCount)
	switch t := lastStop(c); {
	case t != nil && t.ExitCode == 0:
		how += ", the last on its own, with exit code 0. A service has to keep running, as a server does."
	case t != nil:
		how += fmt.Sprintf(", the last with exit code %d.", t.ExitCode)
	default:
		how += "."
	}
	if warning := w.lastWarning(ctx, p); warning != "" {
		how += " Kubernetes: " + prose.EndSentence(warning)
	}
	lines := int64(crashLines)
	// Stopped, its last run is the container itself, whose log the kubelet keeps; restarted, it's the one before
	opts := &corev1.PodLogOptions{Container: c.Name, Previous: c.State.Terminated == nil, TailLines: &lines}
	out, err := w.clients.CoreV1().Pods(w.namespace).GetLogs(p.Name, opts).DoRaw(ctx)
	if err != nil {
		slog.Warn("couldn't read what a crashed replica printed", "pod", p.Name, "err", err)
	}
	text := strings.TrimSpace(string(out))
	if err == nil && text != "" && !noLog(text) {
		w.log(runlog.Error, "What %s printed last before it stopped:\n%s", p.Name, text)
	}
	return how
}

// lastStop is how the container last stopped: as it is now, stopped, or as its run before was, once it's restarted.
func lastStop(c corev1.ContainerStatus) *corev1.ContainerStateTerminated {
	if c.State.Terminated != nil {
		return c.State.Terminated
	}
	return c.LastTerminationState.Terminated
}

// lastWarning is Kubernetes' latest warning about the Pod that says why, such as a health check that failed, empty
// when it has none. Its back-off between restarts says only that it stopped, which the log says already.
func (w *podWatch) lastWarning(ctx context.Context, p *corev1.Pod) string {
	events, err := w.clients.CoreV1().Events(w.namespace).List(ctx, metav1.ListOptions{
		FieldSelector: "involvedObject.name=" + p.Name + ",type=Warning",
	})
	if err != nil {
		return ""
	}
	telling := slices.DeleteFunc(events.Items, func(e corev1.Event) bool { return e.Reason == "BackOff" })
	if len(telling) == 0 {
		return ""
	}
	latest := slices.MaxFunc(telling, func(a, b corev1.Event) int { return eventTime(a).Compare(eventTime(b)) })
	return latest.Message
}

func eventTime(e corev1.Event) time.Time {
	if !e.LastTimestamp.IsZero() {
		return e.LastTimestamp.Time
	}
	return e.EventTime.Time
}

// pullRefused reports whether a pull failed in a way trying again won't fix: no such image, or no access to it.
func pullRefused(message string) bool {
	m := strings.ToLower(message)
	return strings.Contains(m, "not found") || strings.Contains(m, "unauthorized") || strings.Contains(m, "denied") ||
		strings.Contains(m, "forbidden") || strings.Contains(m, "manifest unknown")
}

func podReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}
