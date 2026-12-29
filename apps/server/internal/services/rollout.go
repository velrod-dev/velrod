package services

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"time"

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
	// lookTimeout bounds each look at the cluster, so one it never answers holds up neither cancelling nor the next look
	lookTimeout = 20 * time.Second
	// slowAfter is how long a replica that may take much longer starts before the log says why Velrod waits
	slowAfter = 5 * time.Minute
	// crashLines is how much of what a crashed replica printed last the log shows
	crashLines = 10
)

// failure says why a rollout won't finish, in a sentence or two for the person to act on.
type failure struct{ reason string }

func (f *failure) Error() string { return f.reason }

// errUnanswered is a look at the cluster that ran past lookTimeout.
var errUnanswered = errors.New("the cluster didn't answer in time")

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
func (w waiter) until(ctx context.Context, look func(context.Context) (done bool, err error)) error {
	var since time.Time
	for {
		if err := w.stop(); err != nil {
			return err
		}
		done, err := bounded(ctx, look)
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

// during does work that can't look itself whether the deploy is stopped: its context ends once it is, and why is what during
// returns.
func (w waiter) during(ctx context.Context, work func(context.Context) error) error {
	ctx, end := context.WithCancelCause(ctx)
	defer end(nil)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(w.poll):
				if err := w.stop(); err != nil {
					end(err)
				}
			}
		}
	}()
	err := work(ctx)
	if stopped, ok := errors.AsType[*cancelled](context.Cause(ctx)); ok && err != nil {
		return stopped
	}
	return err
}

// bounded looks once, for lookTimeout at most.
func bounded(ctx context.Context, look func(context.Context) (done bool, err error)) (bool, error) {
	within, cancel := context.WithTimeout(ctx, lookTimeout)
	defer cancel()
	done, err := look(within)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		err = errUnanswered
	}
	return done, err
}

// retry looks until it's done, for within at most, requests that never answer included. What fails is tried again, the
// log saying so once, and is the error in the end.
func (w waiter) retry(ctx context.Context, within time.Duration, log logf, doing string, look func(context.Context) (done bool, err error)) error {
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	var why error
	err := w.until(ctx, func(context.Context) (bool, error) {
		done, err := bounded(ctx, look)
		if err != nil && ctx.Err() != nil {
			// Cut off as its time ran out, which says less than what failed before
			return false, nil
		}
		if err != nil && why == nil {
			log(runlog.Warning, "Velrod couldn't %s, so it tries again: %s", doing, cmp.Or(knownReason(err), prose.Sentence(err)))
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
	// holder is the one node that can run it, as its volumes are on its disk, empty when any may
	holder string
	log    logf
	// unschedulable is when each Pod first couldn't be placed, by podKey
	unschedulable map[string]time.Time
	// before is how often each container had restarted before the wait, by restartsKey: how it stopped then says nothing
	// of the release
	before map[string]int32
}

// podKey tells a Pod from the next, which a StatefulSet gives the same name.
func podKey(p *corev1.Pod) string { return string(p.UID) + "/" + p.Name }

func restartsKey(p *corev1.Pod, c corev1.ContainerStatus) string { return podKey(p) + "/" + c.Name }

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

// rollout follows a workload until every replica of release number runs its template and is available, as kubectl
// rollout status does, saying how it goes in the log. It gives up early, with a *failure saying why, when a new
// replica won't run.
type rollout struct {
	podWatch
	runsAs   workloadKind
	hostname string
	service  string
	number   int
	// timedOut is the workload's timedOut as the release was applied: Kubernetes keeps saying it of the one before until
	// this one gets somewhere
	timedOut *timedOut
	// lead sends the visitors of the service's domains to the release, as soon as half its replicas are ready: those of the
	// one before may listen elsewhere, and go as the last of these come. Led is whether it has
	lead func(ctx context.Context) error
	led  bool
	// keep has the disks its volumes came as outlive their claims, and reports whether there's one for each yet. Kept is
	// whether there is, before which it isn't live, as what it writes could be lost
	keep func(ctx context.Context) (bool, error)
	kept bool

	// What the log said already of each replica, and of them all
	said     map[string]string
	progress string
	// How far it got at most, and when it last got further, and whether the log said why it may take a while
	furthest int
	moved    time.Time
	slow     bool
}

// wait follows the rollout until it's done, a replica fails it, or ctx ends.
func (r *rollout) wait(ctx context.Context) error {
	r.said, r.furthest, r.moved = map[string]string{}, math.MinInt, r.now()
	return r.until(ctx, r.check)
}

// check reads the workload and its new replicas once, and reports whether the rollout is done.
func (r *rollout) check(ctx context.Context) (bool, error) {
	w, err := r.runsAs.get(ctx, r.clients, r.namespace, r.hostname)
	if err != nil {
		return false, err
	}
	if !r.kept {
		if r.kept, err = r.keep(ctx); err != nil {
			return false, fmt.Errorf("keep the disks its volumes are on: %w", err)
		}
	}
	if stalled := r.now().Sub(r.moved); !r.moved.IsZero() {
		start, stall := r.runsAs.patience()
		if stalled >= stall {
			return false, &failure{fmt.Sprintf("It got no further for %d minutes, so Velrod stopped waiting for it.", int(stalled.Minutes()))}
		}
		if stalled >= slowAfter && start > slowAfter && !r.slow {
			r.slow = true
			r.log(runlog.Warning, "It still isn't ready. It may be going through its data, as a database does after it was cut off, "+
				"so Velrod gives it %d minutes in all. If it never will be, cancel the deploy.", int(start.Minutes()))
		}
	}
	if !w.settled {
		return false, nil
	}
	if o := w.timedOut; o != nil && (r.timedOut == nil || !o.at.Equal(r.timedOut.at)) {
		return false, &failure{"Kubernetes stopped waiting for it: " + prose.EndSentence(o.message)}
	}
	pods, err := r.clients.CoreV1().Pods(r.namespace).List(ctx, metav1.ListOptions{LabelSelector: serviceLabel + "=" + r.service})
	if err != nil {
		return false, err
	}
	ready := 0
	for i := range pods.Items {
		p := &pods.Items[i]
		if of := releaseOf(p); of != r.number {
			deleted, err := unstick(ctx, r.clients, r.runsAs, p)
			if err != nil {
				return false, err
			}
			if deleted {
				r.log(runlog.Info, "%s of v%d isn't ready, so Velrod stopped it for v%d to start.", p.Name, of, r.number)
			}
			continue
		}
		if p.DeletionTimestamp != nil {
			continue
		}
		if err := r.follow(ctx, p); err != nil {
			return false, err
		}
		if podReady(p) {
			ready++
		}
	}
	// As kubectl rollout status has it: every replica updated and available, and none of an older template left
	done := w.updated >= w.want && w.replicas <= w.updated && w.available >= w.updated && (r.kept || w.want == 0)
	if !r.led && (done || 2*ready >= w.want) {
		if err := r.lead(ctx); err != nil {
			return false, fmt.Errorf("send its domains' visitors to v%d: %w", r.number, err)
		}
		r.led = true
	}
	// The workload counts every replica available, of the releases before too, so the release's own are counted here
	if progress := fmt.Sprintf("%d of %d replicas of v%d ready.", min(ready, w.want), w.want, r.number); w.want > 0 && progress != r.progress {
		r.progress = progress
		r.log(runlog.Info, "%s", progress)
	}
	// Each step a replica takes counts once, so one that's ready now and then doesn't keep it going
	if far := w.updated + ready - (w.replicas - w.updated); far > r.furthest {
		r.furthest, r.moved = far, r.now()
	}
	return done, nil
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
			since, seen := w.unschedulable[podKey(p)]
			if !seen {
				if w.unschedulable == nil {
					w.unschedulable = map[string]time.Time{}
				}
				w.unschedulable[podKey(p)] = w.now()
			} else if w.now().Sub(since) >= unschedulableFor {
				if w.holder != "" {
					return fmt.Sprintf("Only %s can run it, as its data is there, and it can't now: %s", w.holder, prose.EndSentence(c.Message)), true
				}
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
