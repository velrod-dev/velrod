package services

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	batchv1ac "k8s.io/client-go/applyconfigurations/batch/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

const (
	// preDeployTimeout is the longest a pre-deploy command may run
	preDeployTimeout = 15 * time.Minute
	// preDeployLines is the most of what a pre-deploy command prints that its release's log keeps
	preDeployLines = 1000
	// stopTimeout bounds stopping a pre-deploy command, past the 30 seconds its Pod gets to end on its own
	stopTimeout = time.Minute
	// drainTimeout bounds waiting for the last of a pre-deploy command's output once it's ended
	drainTimeout = 10 * time.Second
)

// preDeploy runs the release's pre-deploy command as its Job and follows it until it ends, writing what it prints to
// the log. It returns a *failure saying why when the command fails, or stop's error when the deploy is cancelled. It
// never leaves the command running: whatever ends the wait before the command does stops it first.
func (d *Deployer) preDeploy(ctx context.Context, c kubernetes.Interface, job *batchv1ac.JobApplyConfiguration, s Settings, log logf,
	stop func() error) error {
	namespace, name := *job.Namespace, *job.Name
	jobs := c.BatchV1().Jobs(namespace)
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
	// quit stops the command, so it can't go on beside what's deployed next, and returns err
	quit := func(err error) error {
		cancelRead()
		output.Wait()
		if err := d.stopJob(ctx, c, namespace, name); err != nil {
			log(runlog.Warning, "Velrod couldn't stop the pre-deploy command, which may run until it's %d minutes old: %s",
				int(preDeployTimeout.Minutes()), prose.Sentence(err))
		}
		return err
	}
	pods := &podWatch{clients: c, namespace: namespace, memory: s.Memory, now: d.now, log: log}
	// look reads the Job and its Pod once, and reports whether the command ended, with a *failure when it failed or won't
	// run
	look := func() (ended bool, err error) {
		j, err := jobs.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		list, err := c.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: batchv1.JobNameLabel + "=" + name})
		if err != nil {
			return false, err
		}
		for i := range list.Items {
			p := &list.Items[i]
			if reason, ok := pods.fails(ctx, p); ok {
				return false, &failure{"The pre-deploy command didn't finish. " + reason}
			}
			if !reading && hasRun(p) {
				reading = true
				output.Go(func() { d.followOutput(readCtx, c, namespace, p.Name, log) })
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

	// One that failed may have reached the cluster all the same
	if _, err := jobs.Apply(ctx, job, applyOptions); err != nil {
		return quit(err)
	}
	log(runlog.Info, "Running the pre-deploy command: %s", s.PreDeploy)
	for {
		if err := stop(); err != nil {
			return quit(err)
		}
		ended, err := look()
		_, failed := errors.AsType[*failure](err)
		switch {
		case ended:
			drain()
			if err == nil {
				log(runlog.Info, "The pre-deploy command finished, after %s.", d.now().Sub(started).Round(time.Second))
			}
			return err
		case failed || pods.lost(err):
			return quit(err)
		}
		select {
		case <-ctx.Done():
			return quit(gaveUp(ctx))
		case <-time.After(d.poll):
		}
	}
}

// stopJob deletes the Job and waits for its Pods to end, trying again while the cluster can't be reached, for
// stopTimeout at most.
func (d *Deployer) stopJob(ctx context.Context, c kubernetes.Interface, namespace, name string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
	defer cancel()
	background := metav1.DeletePropagationBackground
	for {
		err := c.BatchV1().Jobs(namespace).Delete(ctx, name, metav1.DeleteOptions{PropagationPolicy: &background})
		if err == nil || k8serrors.IsNotFound(err) {
			var pods *corev1.PodList
			pods, err = c.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: batchv1.JobNameLabel + "=" + name})
			if err == nil && !slices.ContainsFunc(pods.Items, func(p corev1.Pod) bool { return !hasEnded(&p) }) {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return cmp.Or(err, ctx.Err())
		case <-time.After(d.poll):
		}
	}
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

// followOutput writes what the pre-deploy command's Pod prints to the log as it prints it, up to preDeployLines. Reads
// that break off, as when the tunnel drops, are gone on from, until one that began once the command had ended.
func (d *Deployer) followOutput(ctx context.Context, c kubernetes.Interface, namespace, pod string, log logf) {
	var from time.Time
	printed := 0
	for {
		p, err := c.CoreV1().Pods(namespace).Get(ctx, pod, metav1.GetOptions{})
		ended := k8serrors.IsNotFound(err) || err == nil && hasEnded(p)
		from = readContainer(ctx, c, namespace, pod, "pre-deploy", false, from, nil, func(_ time.Time, text string) bool {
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
		if ended {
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
