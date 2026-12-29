package services

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

const rolloutService = "01a29500-0000-7000-8000-000000000001"

// deploymentAt is the service's Deployment wanting replicas, as its controller last reported it.
func deploymentAt(replicas int32, st appsv1.DeploymentStatus) *appsv1.Deployment {
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "shop", Generation: 2}}
	d.Spec.Replicas = &replicas
	st.ObservedGeneration = cmp.Or(st.ObservedGeneration, 2)
	d.Status = st
	return d
}

// replica is a Pod of release number, placed on a node unless node is empty.
func replica(name string, number int, node string, containers ...corev1.ContainerStatus) *corev1.Pod {
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "shop",
		Labels:      map[string]string{serviceLabel: rolloutService},
		Annotations: map[string]string{releaseAnnotation: fmt.Sprint(number)}}}
	p.Spec.NodeName = node
	p.Spec.Containers = []corev1.Container{{Name: "api"}}
	p.Status.ContainerStatuses = containers
	return p
}

type logged struct{ lines []string }

func (l *logged) log(level runlog.Level, format string, args ...any) {
	l.lines = append(l.lines, string(level)+": "+fmt.Sprintf(format, args...))
}

// always keeps what a rollout asks to be kept
func always(context.Context) (bool, error) { return true, nil }

func newRollout(objs ...runtime.Object) (*rollout, *logged, *time.Time) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	l := &logged{}
	r := &rollout{podWatch: podWatch{clients: fake.NewClientset(objs...), namespace: "shop", memory: 256, log: l.log,
		waiter: waiter{poll: time.Millisecond, now: func() time.Time { return now }, stop: func() error { return nil }}},
		runsAs: deployments{}, hostname: "api", service: rolloutService, number: 2, said: map[string]string{}, lead: nowhere, keep: always}
	return r, l, &now
}

func TestRolloutDone(t *testing.T) {
	for _, c := range []struct {
		name string
		d    *appsv1.Deployment
		want bool
	}{
		{"every replica new and available", deploymentAt(2, appsv1.DeploymentStatus{Replicas: 2, UpdatedReplicas: 2, AvailableReplicas: 2}), true},
		{"not seen by its controller yet", deploymentAt(2, appsv1.DeploymentStatus{ObservedGeneration: 1, Replicas: 2, UpdatedReplicas: 2, AvailableReplicas: 2}), false},
		{"one new replica to come", deploymentAt(2, appsv1.DeploymentStatus{Replicas: 2, UpdatedReplicas: 1, AvailableReplicas: 2}), false},
		{"an old replica still running", deploymentAt(2, appsv1.DeploymentStatus{Replicas: 3, UpdatedReplicas: 2, AvailableReplicas: 3}), false},
		{"a new replica not available yet", deploymentAt(2, appsv1.DeploymentStatus{Replicas: 2, UpdatedReplicas: 2, AvailableReplicas: 1}), false},
		{"stopped", deploymentAt(0, appsv1.DeploymentStatus{}), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, _, _ := newRollout(c.d)
			done, err := r.check(t.Context())
			if done != c.want || err != nil {
				t.Errorf("done %v, err %v", done, err)
			}
		})
	}
}

func TestRolloutFails(t *testing.T) {
	waiting := func(reason, message string, restarts int32) corev1.ContainerStatus {
		return corev1.ContainerStatus{Name: "api", RestartCount: restarts,
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason, Message: message}}}
	}
	oom := waiting("CrashLoopBackOff", "back-off", 1)
	oom.LastTerminationState.Terminated = &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137}
	crashed := waiting("CrashLoopBackOff", "back-off 40s", 3)
	crashed.LastTerminationState.Terminated = &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 1}
	// Stopped this time, not yet restarted: how it stopped is its state now
	exited := corev1.ContainerStatus{Name: "api", RestartCount: 3,
		State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Completed", ExitCode: 0}}}
	stoppedOOM := corev1.ContainerStatus{Name: "api", RestartCount: 1,
		State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137}}}
	warning := &corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: "api-1.warn", Namespace: "shop"}, Type: "Warning", Reason: "Unhealthy",
		InvolvedObject: corev1.ObjectReference{Name: "api-1"}, Message: "Readiness probe failed: connection refused",
		LastTimestamp: metav1.NewTime(time.Date(2026, 12, 21, 11, 59, 0, 0, time.UTC))}
	// Newer, but saying only that it stopped
	backOff := &corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: "api-1.backoff", Namespace: "shop"}, Type: "Warning", Reason: "BackOff",
		InvolvedObject: corev1.ObjectReference{Name: "api-1"}, Message: "Back-off restarting failed container api in pod api-1",
		LastTimestamp: metav1.NewTime(time.Date(2026, 12, 21, 11, 59, 30, 0, time.UTC))}

	for _, c := range []struct {
		name  string
		pod   *corev1.Pod
		extra []runtime.Object
		want  string
	}{
		{"a pull refused", replica("api-1", 2, "w-1", waiting("ErrImagePull", "failed to pull: manifest unknown", 0)),
			nil, "The cluster couldn't pull the image: failed to pull: manifest unknown."},
		{"a pull backing off", replica("api-1", 2, "w-1", waiting("ImagePullBackOff", "Back-off pulling image", 0)),
			nil, "The cluster couldn't pull the image: Back-off pulling image."},
		{"a container that can't start", replica("api-1", 2, "w-1", waiting("CreateContainerConfigError", "secret \"api-env-1\" not found", 0)),
			nil, `Its container couldn't start: secret "api-env-1" not found.`},
		{"out of memory", replica("api-1", 2, "w-1", oom), nil, "It ran out of memory at 256 MiB"},
		{"out of memory, not yet restarted", replica("api-1", 2, "w-1", stoppedOOM), nil, "It ran out of memory at 256 MiB"},
		{"stopping again and again", replica("api-1", 2, "w-1", crashed), []runtime.Object{warning, backOff},
			"It stopped 3 times, the last with exit code 1. Kubernetes: Readiness probe failed: connection refused."},
		{"done as soon as it starts", replica("api-1", 2, "w-1", exited), nil,
			"It stopped 3 times, the last on its own, with exit code 0. A service has to keep running, as a server does."},
	} {
		t.Run(c.name, func(t *testing.T) {
			objs := append([]runtime.Object{deploymentAt(1, appsv1.DeploymentStatus{Replicas: 2, UpdatedReplicas: 1, AvailableReplicas: 1}), c.pod}, c.extra...)
			r, _, _ := newRollout(objs...)
			_, err := r.check(t.Context())
			if err == nil || !strings.HasPrefix(reasonOf(err, deployFailed), c.want) {
				t.Errorf("got %v, want %q", err, c.want)
			}
		})
	}
}

// A release isn't live before the disks it writes to are kept, or losing the namespace would lose them. One that runs no
// replicas has none to wait for
func TestRolloutKeepsDisks(t *testing.T) {
	r, _, _ := newRollout(deploymentAt(2, appsv1.DeploymentStatus{Replicas: 2, UpdatedReplicas: 2, AvailableReplicas: 2}))
	asked, there := 0, false
	r.keep = func(context.Context) (bool, error) { asked++; return there, nil }
	if done, err := r.check(t.Context()); done || err != nil {
		t.Errorf("before there's a disk: done %v, %v", done, err)
	}
	there = true
	for range 2 {
		if done, err := r.check(t.Context()); !done || err != nil {
			t.Errorf("once it's kept: done %v, %v", done, err)
		}
	}
	if asked != 2 {
		t.Errorf("asked %d times, though it was kept the second", asked)
	}
	idle, _, _ := newRollout(deploymentAt(0, appsv1.DeploymentStatus{}))
	idle.keep = func(context.Context) (bool, error) { return false, nil }
	if done, err := idle.check(t.Context()); !done || err != nil {
		t.Errorf("without replicas: done %v, %v", done, err)
	}
	r, _, _ = newRollout(deploymentAt(1, appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1}))
	r.keep = func(context.Context) (bool, error) { return false, errors.New("connection reset by peer") }
	if done, err := r.check(t.Context()); done || err == nil {
		t.Errorf("when it can't be: done %v, %v", done, err)
	}
}

func TestRolloutWaitsOutPassingTrouble(t *testing.T) {
	d := deploymentAt(2, appsv1.DeploymentStatus{Replicas: 3, UpdatedReplicas: 2, AvailableReplicas: 1})
	// A first pull failing for a moment, an old release's replica crashing, and one not yet placed: none fails it yet
	flaky := replica("api-1", 2, "w-1", corev1.ContainerStatus{Name: "api",
		State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ErrImagePull", Message: "i/o timeout"}}})
	old := replica("api-0", 1, "w-1", corev1.ContainerStatus{Name: "api", RestartCount: 9})
	unplaced := replica("api-2", 2, "")
	unplaced.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse,
		Reason: corev1.PodReasonUnschedulable, Message: "0/3 nodes are available: 3 Insufficient memory."}}
	r, l, now := newRollout(d, flaky, old, unplaced)

	if done, err := r.check(t.Context()); done || err != nil {
		t.Fatalf("done %v, err %v", done, err)
	}
	// The old release's replica is available, but none of this release's is ready yet
	for _, want := range []string{"info: api-2 is waiting for a node to take it.", "info: 0 of 2 replicas of v2 ready."} {
		if !slices.Contains(l.lines, want) {
			t.Errorf("log %q, want %q", l.lines, want)
		}
	}
	// No node takes it for a minute, so it fails
	*now = now.Add(unschedulableFor)
	_, err := r.check(t.Context())
	if want := "No node can take it: 0/3 nodes are available: 3 Insufficient memory."; reasonOf(err, deployFailed) != want {
		t.Errorf("got %q, want %q", reasonOf(err, deployFailed), want)
	}
}

// A read that fails for a moment doesn't fail the rollout, and one that keeps failing for a minute does
func TestRolloutUnread(t *testing.T) {
	for _, c := range []struct {
		fails int
		ok    bool
	}{{2, true}, {1000, false}} {
		r, _, now := newRollout(deploymentAt(1, appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1}))
		reads := 0
		r.clients.(*fake.Clientset).PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
			*now = now.Add(10 * time.Second)
			reads++
			return reads <= c.fails, nil, errors.New("connection reset by peer")
		})
		if err := r.wait(t.Context()); (err == nil) != c.ok {
			t.Errorf("failing %d times: %v", c.fails, err)
		}
	}
}

// A look the cluster never answers ends on its own, so cancelling the deploy still works, and the cluster counts as unread
func TestLooksEnd(t *testing.T) {
	never := func(ctx context.Context) (bool, error) {
		<-ctx.Done()
		return false, fmt.Errorf("get the Deployment: %w", ctx.Err())
	}
	synctest.Test(t, func(t *testing.T) {
		start, asked := time.Now(), &cancelled{}
		w := waiter{poll: 2 * time.Second, now: time.Now, stop: func() error {
			if time.Since(start) > 5*time.Second {
				return asked
			}
			return nil
		}}
		if err := w.until(t.Context(), never); !errors.Is(err, asked) || time.Since(start) > 30*time.Second {
			t.Errorf("cancelled, it ended after %s with %v", time.Since(start), err)
		}
		start, w.stop = time.Now(), func() error { return nil }
		if err := w.until(t.Context(), never); !errors.Is(err, errUnanswered) || time.Since(start) > 2*time.Minute {
			t.Errorf("unanswered, it ended after %s with %v", time.Since(start), err)
		}
	})
}

// A rollout lasts for as long as it gets further, however long that is, and ends once it doesn't, though its replicas
// may be ready now and then
func TestRolloutStalls(t *testing.T) {
	for _, tc := range []struct {
		name string
		// each replica takes this long to be ready, and only these many ever are for good
		each  time.Duration
		ready int
		flaps bool
		ok    bool
		took  time.Duration
	}{
		{"slow to start", 5 * time.Minute, 4, false, true, 20 * time.Minute},
		{"stuck on its third", 5 * time.Minute, 2, false, false, 22 * time.Minute},
		{"ready now and then", 5 * time.Minute, 1, true, false, 17 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				c := fake.NewClientset()
				state := func() (ready int) {
					ready = min(int(time.Since(start)/tc.each), tc.ready)
					if tc.flaps && ready == tc.ready && int(time.Since(start)/time.Minute)%2 == 1 {
						ready++
					}
					return ready
				}
				c.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
					n := int32(state())
					st := appsv1.DeploymentStatus{UpdatedReplicas: min(n+1, 4), AvailableReplicas: 4}
					st.Replicas = st.UpdatedReplicas + 4 - n
					return true, deploymentAt(4, st), nil
				})
				c.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
					list := &corev1.PodList{}
					for i := range state() {
						p := replica(fmt.Sprintf("api-%d", i), 2, "w-1")
						p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
						list.Items = append(list.Items, *p)
					}
					return true, list, nil
				})
				r := &rollout{podWatch: podWatch{clients: c, namespace: "shop", memory: 256, log: discard,
					waiter: waiter{poll: 2 * time.Second, now: time.Now, stop: func() error { return nil }}}, runsAs: deployments{}, hostname: "api", service: rolloutService, number: 2, lead: nowhere, keep: always}
				err := r.wait(t.Context())
				if took := time.Since(start); (err == nil) != tc.ok || took < tc.took-time.Minute || took > tc.took+2*time.Minute {
					t.Errorf("after %s: %v", took, err)
				}
				if !tc.ok && !strings.Contains(reasonOf(err, ""), "It got no further for 12 minutes") {
					t.Errorf("reason %q", reasonOf(err, ""))
				}
			})
		})
	}
}

func TestRolloutDeadline(t *testing.T) {
	d := deploymentAt(1, appsv1.DeploymentStatus{Replicas: 2, UpdatedReplicas: 1, Conditions: []appsv1.DeploymentCondition{{
		Type: appsv1.DeploymentProgressing, Status: corev1.ConditionFalse, Reason: "ProgressDeadlineExceeded",
		Message: `ReplicaSet "api-7c9" has timed out progressing`}}})
	r, _, _ := newRollout(d)
	if err := r.wait(t.Context()); !strings.HasPrefix(reasonOf(err, deployFailed), "Kubernetes stopped waiting for it:") {
		t.Errorf("got %v", err)
	}
}

// Work that can't look for itself ends once the deploy is cancelled, whatever it makes of that
func TestDuring(t *testing.T) {
	stop := &cancelled{}
	var asked atomic.Int32
	w := waiter{poll: time.Millisecond, now: time.Now, stop: func() error {
		if asked.Add(1) < 3 {
			return nil
		}
		return stop
	}}
	err := w.during(t.Context(), func(ctx context.Context) error {
		<-ctx.Done()
		return errors.New("the copy broke off")
	})
	if err != stop {
		t.Errorf("cancelled: %v", err)
	}
	failed := errors.New("no room")
	if err := w.during(t.Context(), func(context.Context) error { return failed }); err != failed {
		t.Errorf("failed by itself: %v", err)
	}
}
