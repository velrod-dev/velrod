package services

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

func TestPreDeploy(t *testing.T) {
	tg := target{project: uuid.New(), environment: uuid.New(), service: uuid.New(), namespace: "shop", hostname: "api"}
	settings := Settings{Image: "acme/api:1", CPU: 100, Memory: 256, Replicas: 1, PreDeploy: "./migrate up"}
	job := func() *batchv1.Job {
		return &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "api-v4-pre-deploy", Namespace: "shop"}}
	}
	ended := func(container corev1.ContainerState) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "api-v4-pre-deploy-x", Namespace: "shop",
			Labels: map[string]string{batchv1.JobNameLabel: "api-v4-pre-deploy"}},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "pre-deploy", ContainerID: "containerd://1", State: container}}}}
	}
	exited := func(code int32, reason, message string) corev1.ContainerState {
		return corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: code, Reason: reason, Message: message}}
	}
	for _, c := range []struct {
		name      string
		condition batchv1.JobCondition
		pod       *corev1.Pod
		stop      error
		want      string
	}{
		{name: "finished", condition: batchv1.JobCondition{Type: batchv1.JobComplete}, pod: ended(exited(0, "Completed", ""))},
		{name: "failed", condition: batchv1.JobCondition{Type: batchv1.JobFailed, Reason: batchv1.JobReasonBackoffLimitExceeded},
			pod: ended(exited(3, "Error", "")), want: "The pre-deploy command failed with exit code 3."},
		{name: "no shell", condition: batchv1.JobCondition{Type: batchv1.JobFailed, Reason: batchv1.JobReasonBackoffLimitExceeded},
			pod:  ended(exited(128, "StartError", `exec: "/bin/sh": stat /bin/sh: no such file or directory`)),
			want: "The pre-deploy command couldn't start: exec: \"/bin/sh\": stat /bin/sh: no such file or directory. Velrod runs it with /bin/sh, which the image doesn't have."},
		{name: "too long", condition: batchv1.JobCondition{Type: batchv1.JobFailed, Reason: batchv1.JobReasonDeadlineExceeded},
			want: "The pre-deploy command ran longer than 15 minutes, so it was stopped."},
		{name: "out of memory", pod: ended(exited(137, "OOMKilled", "")),
			want: "The pre-deploy command didn't finish. It ran out of memory at 256 MiB, so it was stopped. Give it more memory, or find what it holds onto."},
		{name: "cancelled", stop: &cancelled{actor.Actor{Name: "Ada"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			objs := []runtime.Object{}
			if c.pod != nil {
				objs = append(objs, c.pod)
			}
			client := fake.NewClientset(objs...)
			// The fake API server runs no Job, so its status is as the Job controller would have it by now
			client.PrependReactor("get", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) {
				j := job()
				if c.condition.Type != "" {
					c.condition.Status = corev1.ConditionTrue
					j.Status.Conditions = []batchv1.JobCondition{c.condition}
				}
				return true, j, nil
			})
			var lines []string
			log := func(_ runlog.Level, format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
			d := &Deployer{poll: time.Millisecond, now: time.Now}
			o := render(tg, spec{number: 4, image: "acme/api:1@sha256:" + strings.Repeat("a", 64), settings: settings})
			err := d.preDeploy(t.Context(), client, o.job, settings, log, func() error { return c.stop })

			switch {
			case c.stop != nil:
				if !errors.Is(err, c.stop) {
					t.Fatalf("got %v", err)
				}
				// Cancelled, the Job goes, with its Pod
				if _, err := client.Tracker().Get(batchv1.SchemeGroupVersion.WithResource("jobs"), "shop", "api-v4-pre-deploy"); err == nil {
					t.Error("the Job stayed")
				}
			case c.want == "":
				if err != nil {
					t.Fatalf("got %v", err)
				}
				// The command's output goes to the log between what Velrod says
				if len(lines) != 3 || lines[0] != "Running the pre-deploy command: ./migrate up" || lines[1] != "fake logs" ||
					!strings.HasPrefix(lines[2], "The pre-deploy command finished, after ") {
					t.Errorf("log %q", lines)
				}
			default:
				if reasonOf(err) != c.want {
					t.Errorf("got %q, want %q", reasonOf(err), c.want)
				}
			}
		})
	}
}

// The Secrets a pre-deploy command reads go first, on their own
func TestApplySecretsFirst(t *testing.T) {
	tg := target{service: uuid.New(), namespace: "shop", hostname: "api"}
	o := render(tg, spec{number: 1, image: "nginx:1@sha256:" + strings.Repeat("a", 64), variables: map[string]string{"A": "1"},
		settings: Settings{Image: "nginx:1", CPU: 100, Memory: 64, Replicas: 1, Ports: []Port{}, PreDeploy: "true"}})
	c := fake.NewClientset()
	var lines []string
	log := func(_ runlog.Level, format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	if _, err := apply(t.Context(), c, objects{secrets: o.secrets}, log); err != nil {
		t.Fatal(err)
	}
	if have := objectNames(t, c, "shop"); !slices.Equal(have, []string{"Secret/" + *o.secrets[0].Name}) {
		t.Errorf("applied %v", have)
	}
	// With nothing to apply, the log says nothing
	if _, err := apply(t.Context(), c, objects{}, log); err != nil || len(lines) != 1 {
		t.Errorf("log %q, %v", lines, err)
	}
}

// A cancel ends the wait for a rollout at its next look
func TestRolloutStops(t *testing.T) {
	stopped := &cancelled{}
	ro := &rollout{clients: fake.NewClientset(deploymentAt(1, appsv1.DeploymentStatus{})), namespace: "shop", hostname: "api",
		service: rolloutService, number: 2, poll: time.Millisecond, now: time.Now, log: discard, stop: func() error { return stopped }}
	if err := ro.wait(t.Context()); !errors.Is(err, stopped) {
		t.Errorf("got %v", err)
	}
}

// A pre-deploy command's Job stays through a prune, for Logs to read for its hour, and goes with its service
func TestJobsOutlivePrunes(t *testing.T) {
	tg := target{project: uuid.New(), environment: uuid.New(), service: uuid.New(), namespace: "shop", hostname: "api"}
	c := fake.NewClientset()
	o := render(tg, spec{number: 1, image: "nginx:1@sha256:" + strings.Repeat("a", 64), settings: Settings{Image: "nginx:1", CPU: 100,
		Memory: 64, Replicas: 1, Ports: []Port{}, PreDeploy: "true"}})
	if _, err := c.BatchV1().Jobs("shop").Apply(t.Context(), o.job, metav1.ApplyOptions{FieldManager: "velrod"}); err != nil {
		t.Fatal(err)
	}
	if _, err := apply(t.Context(), c, o, discard); err != nil {
		t.Fatal(err)
	}
	if err := prune(t.Context(), c, tg, o); err != nil {
		t.Fatal(err)
	}
	if have := objectNames(t, c, "shop"); !slices.Contains(have, "Job/api-v1-pre-deploy") {
		t.Errorf("after a prune: %v", have)
	}
	if err := deleteObjects(t.Context(), c, "shop", tg.service, func(string, string) bool { return true }); err != nil {
		t.Fatal(err)
	}
	if have := objectNames(t, c, "shop"); slices.Contains(have, "Job/api-v1-pre-deploy") {
		t.Errorf("after deleting: %v", have)
	}
}
