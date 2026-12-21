package services

import (
	"bufio"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestSplitTimestamp(t *testing.T) {
	at, text := splitTimestamp("2026-12-21T09:00:00.123456789Z listening on :80")
	if !at.Equal(time.Date(2026, 12, 21, 9, 0, 0, 123456789, time.UTC)) || text != "listening on :80" {
		t.Errorf("got %v %q", at, text)
	}
	// A blank line keeps its time; a line without one is kept whole
	if at, text := splitTimestamp("2026-12-21T09:00:00Z"); at.IsZero() || text != "" {
		t.Errorf("blank: %v %q", at, text)
	}
	if at, text := splitTimestamp("no time here"); !at.IsZero() || text != "no time here" {
		t.Errorf("no time: %v %q", at, text)
	}
}

func TestReadLineCuts(t *testing.T) {
	long := strings.Repeat("é", maxLineBytes) + "\nnext\n"
	r := bufio.NewReaderSize(strings.NewReader(long), 64<<10)
	first, err := readLine(r)
	if err != nil || len(first) > maxLineBytes || !strings.HasPrefix(first, "éé") || !utf8Valid(first) {
		t.Fatalf("first is %d bytes, %v", len(first), err)
	}
	if next, _ := readLine(r); next != "next" {
		t.Errorf("then %q", next)
	}
}

func utf8Valid(s string) bool { return strings.ToValidUTF8(s, "?") == s }

func TestFollowReplicas(t *testing.T) {
	service, other := uuid.New(), uuid.New()
	running := corev1.ContainerStatus{Name: "app", ContainerID: "containerd://1", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}
	pulling := corev1.ContainerStatus{Name: "app", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}}}
	crashed := corev1.ContainerStatus{Name: "app", ContainerID: "containerd://2",
		State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
		LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ContainerID: "containerd://2", ExitCode: 1}}}
	pod := func(name string, s corev1.ContainerStatus, labels map[string]string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "shop", Labels: labels},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{s}}}
	}
	ours := func(label string, id uuid.UUID) map[string]string {
		return map[string]string{"app.kubernetes.io/managed-by": "velrod", label: id.String()}
	}
	clients := fake.NewClientset(
		pod("web-1", running, ours(serviceLabel, service)),
		pod("web-2", pulling, ours(serviceLabel, service)),
		pod("web-3", crashed, ours(serviceLabel, service)),
		pod("web-v2-pre-deploy-x", running, ours(preDeployLabel, service)),
		pod("api-1", running, ours(serviceLabel, other)),
		pod("unrelated", running, map[string]string{"app": "other"}),
	)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	got := map[string]AppLine{}
	_ = followReplicas(ctx, clients, "shop", &service, time.Now().Add(-time.Hour), func(l AppLine) error {
		got[l.Replica] = l
		if len(got) == 3 {
			cancel()
		}
		return nil
	})
	// The fake kubelet prints "fake logs" for any container, with no time: one each of the running replica, the
	// crashed one's last run and the pre-deploy command, and none of the other service's or one waiting for its image
	if len(got) != 3 {
		t.Fatalf("got %+v", got)
	}
	for _, name := range []string{"web-1", "web-3", "web-v2-pre-deploy-x"} {
		if l, ok := got[name]; !ok || l.ServiceID != service || l.Text != "fake logs" {
			t.Errorf("%s: got %+v", name, l)
		}
	}
}
