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
	service := uuid.New()
	running := corev1.ContainerStatus{Name: "app", ContainerID: "containerd://1", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}
	waiting := corev1.ContainerStatus{Name: "app", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}}}
	pod := func(name string, s corev1.ContainerStatus, labels map[string]string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "shop", Labels: labels},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{s}}}
	}
	ours := map[string]string{"app.kubernetes.io/managed-by": "velrod", serviceLabel: service.String()}
	clients := fake.NewClientset(
		pod("web-1", running, ours),
		pod("web-2", waiting, ours),
		pod("other", running, map[string]string{"app": "other"}),
	)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var got []AppLine
	_ = followReplicas(ctx, clients, "shop", "app.kubernetes.io/managed-by=velrod", time.Now().Add(-time.Hour), func(l AppLine) error {
		got = append(got, l)
		cancel()
		return nil
	})
	// The fake kubelet prints "fake logs" for any container, with no time
	if len(got) != 1 || got[0].Replica != "web-1" || got[0].ServiceID != service || got[0].Text != "fake logs" {
		t.Errorf("got %+v", got)
	}
}
