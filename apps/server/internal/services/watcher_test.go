package services

import (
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
		State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}})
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
	if r := st.Replicas[0]; r.Ready || r.Restarts != 4 || r.Reason != "CrashLoopBackOff" || r.Release != 2 || r.Node != "w-2" {
		t.Errorf("crashing %+v", r)
	}
	if r := st.Replicas[2]; !r.Ready || r.StartedAt == nil || !r.StartedAt.Equal(started.Time) {
		t.Errorf("ready %+v", r)
	}
}
