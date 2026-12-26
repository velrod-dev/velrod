package services

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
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
		{name: "cancelled", stop: &cancelled{by: actor.Actor{Name: "Ada"}}},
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
			s := spec{number: 4, image: "acme/api:1@sha256:" + strings.Repeat("a", 64), settings: settings}
			var states []preDeployState
			record := func(s preDeployState) error { states = append(states, s); return nil }
			over, err := d.preDeploy(t.Context(), client, tg, s, preDeployed{}, record, log, func() error { return c.stop })
			if want := []preDeployState{preDeployStarted, preDeployFinished}; c.want == "" && c.stop == nil && !slices.Equal(states, want) {
				t.Errorf("recorded %q", states)
			}
			if !over {
				t.Error("not over")
			}
			// Whatever ended it, the log has what it printed
			if printed := slices.Contains(lines, "fake logs"); printed != (c.pod != nil) {
				t.Errorf("log %q", lines)
			}

			switch {
			case c.stop != nil:
				if !errors.Is(err, c.stop) {
					t.Fatalf("got %v", err)
				}
				// Cancelled before it ran, it never does
				if _, err := client.Tracker().Get(batchv1.SchemeGroupVersion.WithResource("jobs"), "shop", "api-v4-pre-deploy"); err == nil {
					t.Error("it ran")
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
				if reasonOf(err, deployFailed) != c.want {
					t.Errorf("got %q, want %q", reasonOf(err, deployFailed), c.want)
				}
			}
		})
	}
}

// A moment's failure to read the cluster is waited out, and a lasting one leaves the command running, for the deploy to stop
func TestPreDeployUnread(t *testing.T) {
	tg := target{service: uuid.New(), namespace: "shop", hostname: "api"}
	settings := Settings{Image: "acme/api:1", CPU: 100, Memory: 256, Replicas: 1, PreDeploy: "./migrate up"}
	run := func(fails int) (over bool, err error) {
		c := fake.NewClientset()
		reads := 0
		c.PrependReactor("get", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) {
			if reads++; reads <= fails {
				return true, nil, errors.New("connection reset by peer")
			}
			return true, &batchv1.Job{Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}}}, nil
		})
		// Each look is ten seconds after the last
		now := time.Now()
		d := &Deployer{poll: time.Millisecond, now: func() time.Time { now = now.Add(10 * time.Second); return now }}
		s := spec{number: 4, image: "acme/api:1@sha256:" + strings.Repeat("a", 64), settings: settings}
		return d.preDeploy(t.Context(), c, tg, s, preDeployed{}, func(preDeployState) error { return nil }, discard, func() error { return nil })
	}
	if over, err := run(2); err != nil || !over {
		t.Errorf("after a moment's failure: %v, over %v", err, over)
	}
	if over, err := run(1000); err == nil || over {
		t.Errorf("never read: %v, over %v", err, over)
	}
}

// Stopping commands stops those that still run, waits for their Pods to end, and keeps what ended, for Logs
func TestStopCommands(t *testing.T) {
	tg := target{service: uuid.New(), namespace: "shop", hostname: "api"}
	job := func(name string, service uuid.UUID, conditions ...batchv1.JobCondition) *batchv1.Job {
		return &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "shop", Labels: map[string]string{serviceLabel: service.String()}},
			Status: batchv1.JobStatus{Conditions: conditions}}
	}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "api-v4-pre-deploy-x", Namespace: "shop",
		Labels: map[string]string{preDeployLabel: tg.service.String()}}, Status: corev1.PodStatus{Phase: corev1.PodRunning}}
	c := fake.NewClientset(pod, job("api-v3-pre-deploy", tg.service, batchv1.JobCondition{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}),
		job("api-v4-pre-deploy", tg.service), job("web-v1-pre-deploy", uuid.New()))
	lists, ends := 0, 3
	c.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		listed := *pod
		if lists++; lists >= ends {
			listed.Status.Phase = corev1.PodFailed
		}
		return true, &corev1.PodList{Items: []corev1.Pod{listed}}, nil
	})
	pod.CreationTimestamp = metav1.Now()
	d := &Deployer{poll: time.Millisecond, now: time.Now}
	if err := d.stopCommands(t.Context(), c, tg, "", time.Minute, discard); err != nil || lists != 3 {
		t.Errorf("stopCommands = %v, after %d looks", err, lists)
	}
	if have := objectNames(t, c, "shop"); !slices.Equal(have, []string{"Job/api-v3-pre-deploy", "Job/web-v1-pre-deploy"}) {
		t.Errorf("left %v", have)
	}

	lists, ends = 0, 1<<30
	if err := d.stopCommands(t.Context(), c, tg, "", 20*time.Millisecond, discard); err == nil || !strings.Contains(err.Error(), "its Pod api-v4-pre-deploy-x hasn't ended") {
		t.Errorf("one that never ends: %v", err)
	}
	// Its node, cut off, has stopped it by its limit, though its Pod can't say so
	pod.Status.StartTime = new(metav1.NewTime(time.Now().Add(-preDeployOver)))
	if err := d.stopCommands(t.Context(), c, tg, "", 20*time.Millisecond, discard); err != nil {
		t.Errorf("one past its limit: %v", err)
	}
}

// The Secrets a pre-deploy command reads go first, on their own
func TestApplySecretsFirst(t *testing.T) {
	tg := target{service: uuid.New(), namespace: "shop", hostname: "api"}
	o := render(tg, spec{number: 1, image: "nginx:1@sha256:" + strings.Repeat("a", 64), variables: map[string]string{"A": "1"},
		settings: Settings{Image: "nginx:1", CPU: 100, Memory: 64, Replicas: 1, Ports: []Port{}, PreDeploy: "true"}})
	c := fake.NewClientset()
	applied, err := applySecrets(t.Context(), c, o)
	if err != nil {
		t.Fatal(err)
	}
	if have := objectNames(t, c, "shop"); !slices.Equal(have, []string{"Secret/" + *o.secrets[0].Name}) || !slices.Equal(applied, []string{"Secret " + *o.secrets[0].Name}) {
		t.Errorf("applied %v, and says %v", have, applied)
	}
}

// A cancel ends the wait for a rollout at its next look
func TestRolloutStops(t *testing.T) {
	stopped := &cancelled{}
	ro, _, _ := newRollout(deploymentAt(1, appsv1.DeploymentStatus{}))
	ro.stop = func() error { return stopped }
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
	if _, _, err := apply(t.Context(), c, tg, o, discard); err != nil {
		t.Fatal(err)
	}
	if err := prune(t.Context(), c, tg, o, true); err != nil {
		t.Fatal(err)
	}
	if have := objectNames(t, c, "shop"); !slices.Contains(have, "Job/api-v1-pre-deploy") {
		t.Errorf("after a prune: %v", have)
	}
	if err := deleteAll(t.Context(), c, tg); err != nil {
		t.Fatal(err)
	}
	if have := objectNames(t, c, "shop"); slices.Contains(have, "Job/api-v1-pre-deploy") {
		t.Errorf("after deleting: %v", have)
	}
}

// What the command prints is read on from where a broken connection left off, each line once and whole, two of them
// printed at once, even once the command has ended
func TestFollowOutputGoesOn(t *testing.T) {
	const one, two, last = "2026-12-21T09:00:00.1Z step 1\n", "2026-12-21T09:00:00.1Z step 2\n", "2026-12-21T09:00:01.3Z done\n"
	const more = "2026-12-21T09:00:02.1Z bye\n"
	reads := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/log") {
			pod := corev1.Pod{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"}, Status: corev1.PodStatus{Phase: corev1.PodRunning}}
			if reads >= 3 {
				pod.Status.Phase = corev1.PodSucceeded
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(pod)
			return
		}
		switch reads++; reads {
		case 1:
			_, _ = io.WriteString(w, one+two[:len(two)-4])
			_ = http.NewResponseController(w).Flush()
			panic(http.ErrAbortHandler)
		case 2:
			w.WriteHeader(http.StatusBadGateway)
		case 3:
			_, _ = io.WriteString(w, one+two)
		case 4:
			_, _ = io.WriteString(w, last+more[:len(more)-3])
			_ = http.NewResponseController(w).Flush()
			panic(http.ErrAbortHandler)
		default:
			_, _ = io.WriteString(w, last+more)
		}
	}))
	defer srv.Close()
	clients, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	d := &Deployer{poll: time.Millisecond}
	d.followOutput(t.Context(), clients, "shop", "api-v4-pre-deploy-x", time.Time{}, func(_ runlog.Level, format string, args ...any) {
		lines = append(lines, fmt.Sprintf(format, args...))
	})
	if !slices.Equal(lines, []string{"step 1", "step 2", "done", "bye"}) || reads != 5 {
		t.Errorf("after %d reads: %q", reads, lines)
	}
}
