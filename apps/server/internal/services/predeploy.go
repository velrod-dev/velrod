package services

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

const (
	// preDeployTimeout is the longest a pre-deploy command may run
	preDeployTimeout = 15 * time.Minute
	// preDeployOver is how long after it started a pre-deploy command has ended for sure, as its node stops it even while
	// it's cut off from the cluster, with a while for its last seconds and clocks that differ
	preDeployOver = preDeployTimeout + 2*time.Minute
	// preDeployLines is the most of what a pre-deploy command prints that its release's log keeps
	preDeployLines = 1000
	// stopTimeout bounds stopping an earlier pre-deploy command, past the 30 seconds its Pod gets to end on its own
	stopTimeout = time.Minute
	// drainTimeout bounds waiting for the last of a pre-deploy command's output once it's ended
	drainTimeout = 10 * time.Second
)

// preDeploy runs the release's pre-deploy command as its Job, with its Secrets, or goes on with it when an earlier try ran
// it, and follows it until it ends, writing what it prints to the log. It returns a *failure saying why when the command
// fails, or stop's error when the deploy is cancelled, and whether the command is over: what ends the wait before the
// command does leaves it running. How far it gets, it records, so it never runs twice.
func (d *Deployer) preDeploy(ctx context.Context, c kubernetes.Interface, t target, s spec, was preDeployed, record func(preDeployState) error,
	log logf, stop func() error) (over bool, err error) {
	// Until this try runs it, only an earlier one may have
	over = was.state != preDeployStarted
	if err := stop(); err != nil {
		return over, err
	}
	ctx, cancel := context.WithTimeout(ctx, preDeployOver)
	defer cancel()
	objs := render(t, s)
	if _, err := applySecrets(ctx, c, objs); err != nil {
		return over, err
	}
	name, jobs := *objs.job.Name, c.BatchV1().Jobs(t.namespace)
	started := d.now()
	readCtx, cancelRead := context.WithCancel(ctx)
	defer cancelRead()
	var output sync.WaitGroup
	reading := false
	// drain waits for the output to end, as it does once the command has, for a moment at most
	drain := func() {
		done := make(chan struct{})
		go func() { output.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(drainTimeout):
			cancelRead()
			<-done
		}
	}
	pods := &podWatch{waiter: d.waiter(stop), clients: c, namespace: t.namespace, memory: s.settings.Memory, log: log}
	// look reads the Job and its Pod once, and reports whether the command ended, with a *failure when it failed or won't
	// run
	look := func(ctx context.Context) (ended bool, err error) {
		j, err := jobs.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		list, err := c.CoreV1().Pods(t.namespace).List(ctx, metav1.ListOptions{LabelSelector: batchv1.JobNameLabel + "=" + name})
		if err != nil {
			return false, err
		}
		for i := range list.Items {
			p := &list.Items[i]
			// First, so the log has what it printed however its Pod ended
			if !reading && hasRun(p) {
				reading = true
				output.Go(func() { d.followOutput(readCtx, c, t.namespace, p.Name, was.since, log) })
			}
			if reason, ok := pods.fails(ctx, p); ok {
				return hasEnded(p), &failure{"The pre-deploy command didn't finish. " + reason}
			}
		}
		for _, cond := range j.Status.Conditions {
			if cond.Status != corev1.ConditionTrue {
				continue
			}
			switch cond.Type {
			case batchv1.JobComplete:
				return true, nil
			case batchv1.JobFailed:
				return true, &failure{preDeployFailed(cond, list.Items)}
			}
		}
		return false, nil
	}

	if over {
		// Recorded first, as a request that fails may have reached the cluster all the same
		if err := record(preDeployStarted); err != nil {
			return true, err
		}
		if _, err := jobs.Apply(ctx, objs.job, applyOptions); err != nil {
			return false, err
		}
		log(runlog.Info, "Running the pre-deploy command: %s", s.settings.PreDeploy)
	} else if _, err := jobs.Get(ctx, name, metav1.GetOptions{}); k8serrors.IsNotFound(err) {
		return true, &failure{"Velrod can't tell how the pre-deploy command ended, as its Job is gone from the cluster, and won't run it twice on its own. Deploy again to run it again."}
	}
	over = false
	err = pods.until(ctx, func(ctx context.Context) (_ bool, err error) {
		over, err = look(ctx)
		return over, err
	})
	if !over {
		cancelRead()
		output.Wait()
		return false, err
	}
	drain()
	if err == nil {
		if err := record(preDeployFinished); err != nil {
			slog.Warn("couldn't record that a pre-deploy command finished", "job", name, "err", err)
		}
		log(runlog.Info, "The pre-deploy command finished, after %s.", d.now().Sub(started).Round(time.Second))
	}
	return true, err
}

// endCommands stops the service's pre-deploy commands for within at most, and says so in the log when it couldn't, but for
// the worker stopping, after which the next try stops them.
func (d *Deployer) endCommands(ctx context.Context, c kubernetes.Interface, t target, within time.Duration, log logf) {
	if err := d.stopCommands(ctx, c, t, "", within, log); err != nil && !stopping(ctx) {
		log(runlog.Warning, "Velrod couldn't stop the pre-deploy command, which its node stops when it's %d minutes old: %s",
			int(preDeployTimeout.Minutes()), prose.Sentence(err))
	}
}

// stopCommands stops the service's pre-deploy commands that could still run, but the one of the Job named but, if any, and
// waits for their Pods to end, for within at most.
func (d *Deployer) stopCommands(ctx context.Context, c kubernetes.Interface, t target, but string, within time.Duration, log logf) error {
	jobs, pods := c.BatchV1().Jobs(t.namespace), c.CoreV1().Pods(t.namespace)
	background := metav1.DeletePropagationBackground
	running := ""
	err := d.waiter(func() error { return nil }).retry(ctx, within, log, "stop pre-deploy commands", func(ctx context.Context) (bool, error) {
		running = ""
		made, err := jobs.List(ctx, metav1.ListOptions{LabelSelector: serviceLabel + "=" + t.service.String()})
		if err != nil {
			return false, err
		}
		for _, j := range made.Items {
			if j.Name == but || slices.ContainsFunc(j.Status.Conditions, jobEnded) {
				continue
			}
			if err := jobs.Delete(ctx, j.Name, metav1.DeleteOptions{PropagationPolicy: &background}); err != nil && !k8serrors.IsNotFound(err) {
				return false, err
			}
			log(runlog.Info, "Stopping the pre-deploy command of the Job %s.", j.Name)
		}
		list, err := pods.List(ctx, metav1.ListOptions{LabelSelector: preDeployLabel + "=" + t.service.String()})
		if err != nil {
			return false, err
		}
		for _, p := range list.Items {
			if p.Labels[batchv1.JobNameLabel] == but && but != "" || hasEnded(&p) {
				continue
			}
			if since := cmp.Or(p.Status.StartTime, &p.CreationTimestamp); d.now().Sub(since.Time) < preDeployOver {
				running = p.Name
			}
		}
		return running == "", nil
	})
	if err != nil && running != "" {
		return fmt.Errorf("its Pod %s hasn't ended, as when its node is down", running)
	}
	return err
}

// jobEnded reports whether the condition says its Job is over.
func jobEnded(c batchv1.JobCondition) bool {
	return c.Status == corev1.ConditionTrue && (c.Type == batchv1.JobComplete || c.Type == batchv1.JobFailed)
}

// hasEnded reports whether the Pod's container has stopped for good, as a Job's never starts again.
func hasEnded(p *corev1.Pod) bool {
	return p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed ||
		slices.ContainsFunc(p.Status.ContainerStatuses, func(c corev1.ContainerStatus) bool { return c.State.Terminated != nil })
}

// hasRun reports whether the Pod's container has started, so it has output to read.
func hasRun(p *corev1.Pod) bool {
	for _, c := range p.Status.ContainerStatuses {
		if c.ContainerID != "" && c.State.Waiting == nil {
			return true
		}
	}
	return false
}

// followOutput writes what the pre-deploy command's Pod prints to the log as it prints it, from since, up to
// preDeployLines. Reads that break off, as when the tunnel drops, are gone on from, until one that began once the
// command had ended reaches the end.
func (d *Deployer) followOutput(ctx context.Context, c kubernetes.Interface, namespace, pod string, since time.Time, log logf) {
	from := place{at: since}
	printed := 0
	for {
		p, err := c.CoreV1().Pods(namespace).Get(ctx, pod, metav1.GetOptions{})
		ended := k8serrors.IsNotFound(err) || err == nil && hasEnded(p)
		var whole bool
		from, whole = readContainer(ctx, c, namespace, pod, "pre-deploy", false, from, nil, func(_ time.Time, text string) bool {
			printed++
			switch {
			case printed <= preDeployLines:
				log(runlog.Info, "%s", text)
			case printed == preDeployLines+1:
				log(runlog.Warning, "It printed more than %d lines, so this log keeps only the first %d; Logs has all of them for an hour.",
					preDeployLines, preDeployLines)
			}
			return true
		})
		if ended && whole {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(d.poll):
		}
	}
}

// preDeployFailed says why the pre-deploy command failed, from its Job's condition and how its container stopped. Running
// out of memory, its Pod fails the deploy first.
func preDeployFailed(cond batchv1.JobCondition, pods []corev1.Pod) string {
	if cond.Reason == batchv1.JobReasonDeadlineExceeded {
		return fmt.Sprintf("The pre-deploy command ran longer than %d minutes, so it was stopped.", int(preDeployTimeout.Minutes()))
	}
	for _, p := range pods {
		for _, c := range p.Status.ContainerStatuses {
			t := c.State.Terminated
			switch {
			case t == nil:
			case t.Reason == "StartError":
				reason := "The pre-deploy command couldn't start: " + prose.EndSentence(t.Message)
				if strings.Contains(t.Message, "/bin/sh") {
					reason += " Velrod runs it with /bin/sh, which the image doesn't have."
				}
				return reason
			default:
				return fmt.Sprintf("The pre-deploy command failed with exit code %d.", t.ExitCode)
			}
		}
	}
	return "The pre-deploy command failed: " + prose.EndSentence(cond.Message)
}
