package services

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"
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
	if err != nil || len(first) > maxLineBytes || !strings.HasPrefix(first, "éé") {
		t.Fatalf("first is %d bytes, %v", len(first), err)
	}
	if next, _ := readLine(r); next != "next" {
		t.Errorf("then %q", next)
	}
}

// TestReadContainer reads from an API server that, as the real one, takes the time to start from in whole seconds.
func TestReadContainer(t *testing.T) {
	var asked url.Values
	body := "2026-12-21T09:00:00.100Z sent\n2026-12-21T09:00:00.200Z last\n2026-12-21T09:00:00.300Z next\n"
	status, cut := http.StatusOK, false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.URL.Query()
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
		if cut {
			_ = http.NewResponseController(w).Flush()
			panic(http.ErrAbortHandler)
		}
	}))
	defer srv.Close()
	clients, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	var next place
	var whole bool
	read := func(previous bool, from place) (got []string) {
		next, whole = readContainer(t.Context(), clients, "shop", "web-1", "app", previous, from, nil, func(_ time.Time, text string) bool {
			got = append(got, text)
			return true
		})
		return got
	}
	last := place{at: time.Date(2026, 12, 21, 9, 0, 0, 200_000_000, time.UTC), lines: 1}
	if got := read(false, last); !slices.Equal(got, []string{"next"}) || !whole || asked.Get("follow") != "true" || asked.Get("previous") != "" {
		t.Errorf("on from the last line: %q, asked %v", got, asked)
	}
	// Of lines of the same time, only those passed on already are left out
	body = strings.ReplaceAll(body, ".300Z", ".200Z")
	if got := read(false, last); !slices.Equal(got, []string{"next"}) || next.lines != 2 || !next.at.Equal(last.at) {
		t.Errorf("on from the first of two lines at once: %q, to %+v", got, next)
	}
	if got := read(false, next); got != nil {
		t.Errorf("on from both: %q", got)
	}
	if got := read(true, place{}); len(got) != 3 || asked.Get("previous") != "true" || asked.Get("follow") != "" {
		t.Errorf("the run before: %q, asked %v", got, asked)
	}
	// A tail that's all of one time may have begun part way through its lines, so none of them come again
	tail := int64(2)
	body = "2026-12-21T09:00:00.200Z second\n2026-12-21T09:00:00.200Z third\n"
	next, _ = readContainer(t.Context(), clients, "shop", "web-1", "app", false, place{}, &tail, func(time.Time, string) bool { return true })
	body = "2026-12-21T09:00:00.200Z first\n" + body + "2026-12-21T09:00:00.300Z fourth\n"
	if got := read(false, next); !slices.Equal(got, []string{"fourth"}) {
		t.Errorf("on from a tail that's all of one time: %q", got)
	}
	body = "unable to retrieve container logs for containerd://1"
	if got := read(true, place{}); got != nil {
		t.Errorf("a log that's gone: %q", got)
	}
	body = "2026-12-21T09:00:00.100Z sent\n2026-12-21T09:00:00.200Z no newline"
	if got := read(false, place{}); !slices.Equal(got, []string{"sent", "no newline"}) {
		t.Errorf("a log that ends without a newline: %q", got)
	}
	// Cut off, there's more to read, as there may be when the kubelet's out of reach; refused, there's nothing
	cut = true
	if got := read(false, place{}); !slices.Equal(got, []string{"sent"}) || whole {
		t.Errorf("cut off: %q, whole: %v", got, whole)
	}
	cut = false
	for code, gone := range map[int]bool{http.StatusBadGateway: false, http.StatusBadRequest: true, http.StatusNotFound: true} {
		if status = code; read(true, place{}) != nil || whole != gone {
			t.Errorf("answered %d, whole: %v", code, whole)
		}
	}
}

func TestFollowReplicas(t *testing.T) {
	service, other := uuid.New(), uuid.New()
	running := corev1.ContainerStatus{Name: "app", ContainerID: "containerd://1", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}
	pulling := corev1.ContainerStatus{Name: "app", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}}}
	crashed := corev1.ContainerStatus{Name: "app", ContainerID: "containerd://2",
		State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
		LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ContainerID: "containerd://2", ExitCode: 1}}}
	restarted := corev1.ContainerStatus{Name: "app", ContainerID: "containerd://4", RestartCount: 1, State: running.State,
		LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ContainerID: "containerd://3", ExitCode: 1}}}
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
		pod("web-4", restarted, ours(serviceLabel, service)),
		pod("web-v2-pre-deploy-x", running, ours(preDeployLabel, service)),
		pod("api-1", running, ours(serviceLabel, other)),
		pod("unrelated", running, map[string]string{"app": "other"}),
	)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	got := map[string]int{}
	total := 0
	_ = followReplicas(ctx, clients, "shop", &service, time.Now().Add(-time.Hour), func(l AppLine) error {
		if l.ServiceID != service || l.Text != "fake logs" {
			t.Errorf("got %+v", l)
		}
		got[l.Replica]++
		if total++; total == 5 {
			cancel()
		}
		return nil
	})
	// The fake kubelet prints "fake logs" for any container, with no time: one each of the running replica, the
	// crashed one's last run and the pre-deploy command, two of the one that restarted, for the run before too, and
	// none of the other service's or one waiting for its image
	if want := map[string]int{"web-1": 1, "web-3": 1, "web-4": 2, "web-v2-pre-deploy-x": 1}; !maps.Equal(got, want) {
		t.Errorf("lines by replica %v, want %v", got, want)
	}
	// The crashed one's was read as its run before, which it still is should it start again meanwhile
	before := 0
	for _, a := range clients.Actions() {
		if log, ok := a.(k8stesting.GenericAction); ok && log.GetValue().(*corev1.PodLogOptions).Previous {
			before++
		}
	}
	if before != 2 {
		t.Errorf("%d reads of a run before, want the crashed one's and the restarted one's", before)
	}
}

// A read that breaks off is gone on from, of a container that has stopped too, and of the run before it restarted, whose
// lines come before those of the one it's on
func TestFollowReplicasGoesOn(t *testing.T) {
	stopped := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ContainerID: "containerd://1", ExitCode: 1}}
	pod := func(name string, s corev1.ContainerStatus) corev1.Pod {
		s.Name = "app"
		return corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{serviceLabel: uuid.NewString()}},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{s}}}
	}
	list := corev1.PodList{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PodList"}, Items: []corev1.Pod{
		pod("job", corev1.ContainerStatus{ContainerID: "containerd://1", State: stopped}),
		pod("web", corev1.ContainerStatus{ContainerID: "containerd://2", RestartCount: 1, LastTerminationState: stopped, State: stopped}),
	}}
	one, two, now := "2026-12-21T09:00:00.1Z one\n", "2026-12-21T09:00:01.2Z two\n", "2026-12-21T09:00:02.3Z now\n"
	var mu sync.Mutex
	reads := map[string][]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/log") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(list)
			return
		}
		run := path.Base(path.Dir(r.URL.Path)) + r.URL.Query().Get("previous")
		mu.Lock()
		reads[run] = append(reads[run], r.URL.Query().Get("tailLines"))
		n := len(reads[run])
		mu.Unlock()
		switch {
		case run == "web":
			_, _ = io.WriteString(w, now)
		case n == 1:
			// Before it gives a line, or part way through its second
			if run == "job" {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			_, _ = io.WriteString(w, one+two[:len(two)-3])
			_ = http.NewResponseController(w).Flush()
			panic(http.ErrAbortHandler)
		default:
			_, _ = io.WriteString(w, one+two)
		}
	}))
	defer srv.Close()
	clients, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	// Past the next two lists of replicas, the second of which reads nothing again
	ctx, cancel := context.WithTimeout(t.Context(), 2*replicasEvery+time.Second)
	defer cancel()
	got := map[string][]string{}
	if err := followReplicas(ctx, clients, "shop", nil, time.Time{}, func(l AppLine) error {
		got[l.Replica] = append(got[l.Replica], l.Text)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if want := map[string][]string{"job": {"one", "two"}, "web": {"one", "two", "now"}}; !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("got %q, want %q", got, want)
	}
	// Only a container's first read is of its last lines alone, or what it printed since would be cut short
	if want := map[string][]string{"job": {"500", ""}, "webtrue": {"500", ""}, "web": {""}}; !maps.EqualFunc(reads, want, slices.Equal) {
		t.Errorf("read %q, want %q", reads, want)
	}
}
