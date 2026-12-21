package services

import (
	"slices"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestStatusOf(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	started := metav1.NewTime(now.Add(-time.Hour))
	d := deploymentAt(2, appsv1.DeploymentStatus{Replicas: 3, ReadyReplicas: 2, UpdatedReplicas: 1, AvailableReplicas: 2})

	ready := replica("api-b", 1, "w-1", corev1.ContainerStatus{Name: "api", Ready: true})
	ready.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	ready.Status.StartTime = &started
	crashing := replica("api-c", 2, "w-2", corev1.ContainerStatus{Name: "api", RestartCount: 4,
		State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
		LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 1, FinishedAt: started}}})
	older := replica("api-a", 1, "w-1", corev1.ContainerStatus{Name: "api", Ready: true})
	older.Status.Conditions = ready.Status.Conditions
	going := replica("api-d", 1, "w-2")
	going.DeletionTimestamp = &started

	st := statusOf(d, []*corev1.Pod{ready, crashing, older, going}, now)
	if st.Desired != 2 || st.Ready != 2 || st.Updated != 1 || st.Available != 2 || !st.ReadAt.Equal(now) {
		t.Errorf("counts %+v", st)
	}
	// Newest release first, then by name; one being deleted is left out
	if len(st.Replicas) != 3 || st.Replicas[0].Name != "api-c" || st.Replicas[1].Name != "api-a" || st.Replicas[2].Name != "api-b" {
		t.Fatalf("replicas %+v", st.Replicas)
	}
	if r := st.Replicas[0]; r.Ready || r.Restarts != 4 || r.Reason != "CrashLoopBackOff" || r.Release != 2 || r.Node != "w-2" ||
		r.LastStop == nil || *r.LastStop != (Stop{Reason: "Error", ExitCode: 1, At: started.UTC()}) {
		t.Errorf("crashing %+v", r)
	}
	if r := st.Replicas[1]; r.LastStop != nil {
		t.Errorf("never stopped, yet %+v", r.LastStop)
	}
	if r := st.Replicas[2]; !r.Ready || r.StartedAt == nil || !r.StartedAt.Equal(started.Time) {
		t.Errorf("ready %+v", r)
	}
}

func TestStops(t *testing.T) {
	at := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	stop := func(reason string, code int32, ago time.Duration) *Stop {
		return &Stop{Reason: reason, ExitCode: code, At: at.Add(-ago)}
	}
	before := []Replica{
		{Name: "api-a", Restarts: 0},
		{Name: "api-b", Restarts: 2, LastStop: stop("Completed", 0, time.Minute)},
		{Name: "api-c", Restarts: 1, LastStop: stop("Error", 1, time.Minute)},
		{Name: "api-e", Restarts: 2, LastStop: stop("Error", 1, time.Minute)},
	}
	now := []Replica{
		// Stopped with an error for the first time, and on its own again
		{Name: "api-a", Restarts: 1, Release: 3, LastStop: stop("Error", 2, 0)},
		{Name: "api-b", Restarts: 3, Release: 3, LastStop: stop("Completed", 0, 0)},
		// Ran out of memory
		{Name: "api-c", Restarts: 2, Release: 3, LastStop: stop("OOMKilled", 137, 0)},
		// New since: nothing to compare with, so no event, however often it stopped
		{Name: "api-d", Restarts: 4, Release: 3, LastStop: stop("Error", 1, 0)},
		// A restart counted before the stop that caused it is reported: the same stop as before, so no event yet
		{Name: "api-e", Restarts: 3, Release: 3, LastStop: stop("Error", 1, time.Minute)},
	}
	got := stops(before, now)
	want := []Event{
		{At: at, Release: 3, Kind: EventReplicaCrashed, Message: "api-a stopped with exit code 2; Kubernetes starts it again."},
		{At: at, Release: 3, Kind: EventReplicaCrashed, Message: "api-b stopped on its own, with exit code 0; Kubernetes starts it again."},
		{At: at, Release: 3, Kind: EventReplicaOutOfMemory, Message: "api-c used all its memory, so it was stopped; Kubernetes starts it again."},
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %+v", got)
	}
	// The same reads again: nothing new
	if again := stops(now, now); len(again) != 0 {
		t.Errorf("again %+v", again)
	}
}
