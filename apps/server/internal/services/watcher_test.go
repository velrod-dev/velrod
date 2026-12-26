package services

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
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

	st := statusOf(ofDeployment(d), []*corev1.Pod{ready, crashing, older, going}, now)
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

// A service whose Deployment went while nobody watched stops showing the replicas it had, and what can't be written is
// tried again, and isn't called fresh
func TestWatchReconciles(t *testing.T) {
	store, pool, ctx := newStore(t)
	projectID := project(t, pool, "shop")
	live, err := store.Create(ctx, projectID, New{Name: "API", Settings: web("nginx:1.29"), Deploy: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.begin(ctx, live.Latest.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.finish(ctx, live.Latest.ID, outcome{}); err != nil {
		t.Fatal(err)
	}
	draft, err := store.Create(ctx, projectID, New{Name: "Draft", Settings: web("nginx:1.29")})
	if err != nil {
		t.Fatal(err)
	}
	before := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	now := before.Add(time.Hour)
	w := &Watcher{pool: pool, now: func() time.Time { return now }}
	env := live.Environment
	for _, id := range []uuid.UUID{live.ID, draft.ID} {
		if err := w.write(ctx, id, env.ID, Status{Desired: 1, Ready: 1, Replicas: []Replica{{Name: "api-a", Ready: true}}, ReadAt: before}); err != nil {
			t.Fatal(err)
		}
	}
	status := func(id uuid.UUID) *Status {
		svc, err := store.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return svc.Status
	}
	cw := &clusterWatch{w: w, cluster: env.ClusterID, pending: map[uuid.UUID]uuid.UUID{}}
	none := func(labels.Selector) ([]*appsv1.Deployment, error) { return nil, nil }
	noPods := func(labels.Selector) ([]*corev1.Pod, error) { return nil, nil }

	if err := cw.queueAll(ctx); err != nil || len(cw.pending) != 2 {
		t.Fatalf("queued %v, %v", cw.pending, err)
	}
	cw.flush(ctx, func(labels.Selector) ([]*appsv1.Deployment, error) { return nil, errors.New("not yet") }, noPods)
	if len(cw.pending) != 2 {
		t.Errorf("after a flush that failed, %d wait", len(cw.pending))
	}
	c := fake.NewClientset()
	cw.markFresh(ctx, c)
	if st := status(live.ID); !st.ReadAt.Equal(before) {
		t.Errorf("called fresh at %v before it was written", st.ReadAt)
	}
	cw.flush(ctx, none, noPods)
	if st := status(live.ID); st == nil || st.Desired != 1 || st.Ready != 0 || len(st.Replicas) != 0 || !st.ReadAt.Equal(now) {
		t.Errorf("with its Deployment gone: %+v", st)
	}
	if st := status(draft.ID); st != nil || len(cw.pending) != 0 {
		t.Errorf("never live: %+v, %d wait", st, len(cw.pending))
	}
	now = now.Add(time.Minute)
	cw.markFresh(ctx, c)
	if st := status(live.ID); !st.ReadAt.Equal(now) {
		t.Errorf("read at %v once it's written, want %v", st.ReadAt, now)
	}
	// Its cluster gone without a word, no watch fails, but nobody knows how its services are
	last := now
	now = now.Add(time.Minute)
	c.PrependReactor("list", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, context.DeadlineExceeded })
	cw.markFresh(ctx, c)
	if st := status(live.ID); !st.ReadAt.Equal(last) {
		t.Errorf("called fresh at %v with its cluster gone since %v", st.ReadAt, last)
	}

	// One that isn't this Velrod's is left out, not tried again for good, whatever happens to its replicas
	crashed := replica("other-a", 1, "w-1", corev1.ContainerStatus{Name: "other", RestartCount: 1,
		LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 1, FinishedAt: metav1.NewTime(now)}}})
	for range 2 {
		cw.queue(uuid.New(), env.ID)
		cw.flush(ctx, func(labels.Selector) ([]*appsv1.Deployment, error) {
			return []*appsv1.Deployment{deploymentAt(1, appsv1.DeploymentStatus{Replicas: 1})}, nil
		}, func(labels.Selector) ([]*corev1.Pod, error) { return []*corev1.Pod{crashed}, nil })
	}
	if len(cw.pending) != 0 {
		t.Errorf("%d of another Velrod's wait", len(cw.pending))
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

// A watch that can't read what Velrod has ends with its error, for the next reconcile to start it again
func TestWatchEndsOnErrors(t *testing.T) {
	_, pool, ctx := newStore(t)
	closed, err := pgxpool.NewWithConfig(ctx, pool.Config())
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	w := &Watcher{pool: closed, connect: connected{fake.NewClientset()}, now: time.Now}
	cw := w.watch(ctx, clusters.Cluster{ID: uuid.New(), Name: "Lab"})
	select {
	case <-cw.done:
	case <-time.After(5 * time.Second):
		t.Fatal("still watching")
	}
	if !cw.failed() {
		t.Error("it ended with no error")
	}
}
