package services

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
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
	// drainTimeout bounds waiting for the last of a pre-deploy command's output once it's ended
	drainTimeout = 10 * time.Second
)

// preDeploy runs the release's pre-deploy command as its Job and follows it until it ends, writing what it prints to
// the log. It returns a *failure saying why when the command fails, or stop's error, after deleting the Job, when the
// deploy is cancelled.
func (d *Deployer) preDeploy(ctx context.Context, c kubernetes.Interface, job *batchv1ac.JobApplyConfiguration, s Settings, log logf,
	stop func() error) error {
	namespace, name := *job.Namespace, *job.Name
	jobs := c.BatchV1().Jobs(namespace)
	if _, err := jobs.Apply(ctx, job, metav1.ApplyOptions{FieldManager: "velrod", Force: true}); err != nil {
		return err
	}
	started := d.now()
	log(runlog.Info, "Running the pre-deploy command: %s", s.PreDeploy)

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
	discard := func() {
		cancelRead()
		output.Wait()
		background := metav1.DeletePropagationBackground
		_ = jobs.Delete(context.WithoutCancel(ctx), name, metav1.DeleteOptions{PropagationPolicy: &background})
	}
	pods := &rollout{clients: c, namespace: namespace, memory: s.Memory, now: d.now, log: log, unschedulable: map[string]time.Time{}}
	for {
		if err := stop(); err != nil {
			discard()
			return err
		}
		j, err := jobs.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		list, err := c.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: batchv1.JobNameLabel + "=" + name})
		if err != nil {
			return err
		}
		for i := range list.Items {
			p := &list.Items[i]
			if reason, ok := pods.fails(ctx, p); ok {
				discard()
				return &failure{"The pre-deploy command didn't finish. " + reason}
			}
			if !reading && hasRun(p) {
				reading = true
				output.Go(func() { followOutput(readCtx, c, namespace, p.Name, log) })
			}
		}
		for _, cond := range j.Status.Conditions {
			if cond.Status != corev1.ConditionTrue {
				continue
			}
			switch cond.Type {
			case batchv1.JobComplete:
				drain()
				log(runlog.Info, "The pre-deploy command finished, after %s.", d.now().Sub(started).Round(time.Second))
				return nil
			case batchv1.JobFailed:
				drain()
				return &failure{preDeployFailed(cond, list.Items)}
			}
		}
		select {
		case <-ctx.Done():
			discard()
			return &failure{"It took longer than Velrod waits for a deploy."}
		case <-time.After(d.poll):
		}
	}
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

// followOutput writes what the pre-deploy command's Pod prints to the log as it prints it, up to preDeployLines.
func followOutput(ctx context.Context, c kubernetes.Interface, namespace, pod string, log logf) {
	printed := 0
	readContainer(ctx, c, namespace, pod, "pre-deploy", time.Time{}, nil, func(_ time.Time, text string) bool {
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
