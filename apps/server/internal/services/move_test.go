package services

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/velrod-dev/velrod/apps/server/internal/volumes"
)

// held is a lab whose service runs v1 with a volume made on w-1, of a cluster that has w-2 too.
type held struct {
	*lab
	volume uuid.UUID
	nodes  map[string]uuid.UUID
}

func newHeld(t *testing.T) *held {
	t.Helper()
	h := &held{lab: newLab(t, web("nginx:1.29")), nodes: map[string]uuid.UUID{}}
	// The fake API server has no scale subresource, so this one reads and sets the StatefulSet's replicas, as Kubernetes does
	sets := appsv1.SchemeGroupVersion.WithResource("statefulsets")
	set := func() (*appsv1.StatefulSet, error) {
		obj, err := h.c.Tracker().Get(sets, "shop-production", "api")
		if err != nil {
			return nil, err
		}
		return obj.(*appsv1.StatefulSet), nil
	}
	h.c.PrependReactor("get", "statefulsets", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "scale" {
			return false, nil, nil
		}
		s, err := set()
		if err != nil {
			return true, nil, err
		}
		return true, &autoscalingv1.Scale{ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "shop-production"}, Spec: autoscalingv1.ScaleSpec{Replicas: *s.Spec.Replicas}}, nil
	})
	h.c.PrependReactor("update", "statefulsets", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "scale" {
			return false, nil, nil
		}
		to := a.(k8stesting.UpdateAction).GetObject().(*autoscalingv1.Scale)
		s, err := set()
		if err != nil {
			return true, nil, err
		}
		s.Spec.Replicas = &to.Spec.Replicas
		return true, to, h.c.Tracker().Update(sets, s, "shop-production")
	})
	for _, name := range []string{"w-1", "w-2"} {
		var id uuid.UUID
		if err := h.pool.QueryRow(h.ctx, `INSERT INTO nodes (cluster_id, role, name, address, ssh_port, ssh_user) VALUES ($1, 'worker', $2, $2 || '.example.com', 22, 'root') RETURNING id`,
			h.svc.Environment.ClusterID, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		h.nodes[name] = id
	}
	svc, err := h.store.AddVolume(h.ctx, h.svc.ID, volumes.New{Path: "/data", Node: new(h.nodes["w-1"])})
	if err != nil {
		t.Fatal(err)
	}
	h.volume = svc.Volumes[0].ID
	h.deploy(t, ReleaseLive)
	if _, err := h.pool.Exec(h.ctx, `UPDATE volumes SET made_at = now()`); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *held) deploy(t *testing.T, want ReleaseStatus) Release {
	t.Helper()
	queued, err := h.store.Deploy(h.ctx, []uuid.UUID{h.svc.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.d.deploy(h.ctx, queued[0].ID); err != nil {
		t.Fatal(err)
	}
	return h.release(t, queued[0].ID, want)
}

func (h *held) toW2(t *testing.T) Service {
	t.Helper()
	svc, err := h.store.MoveVolumes(h.ctx, h.svc.ID, h.nodes["w-2"])
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

// arrives is moves that have the volumes be on their node from then on, as the keeper's do.
func (h *held) arrives(ctx context.Context, m volumes.Move) error {
	_, err := h.pool.Exec(ctx, `WITH v AS (UPDATE volumes SET node_id = $2 WHERE service_id = $1)
		UPDATE service_settings SET move_to = NULL, moved_at = now() WHERE service_id = $1`, m.Service, m.Node)
	return err
}

// replicas is how many the service's StatefulSet asks for.
func (h *held) replicas(t *testing.T) int32 {
	t.Helper()
	obj, err := h.c.Tracker().Get(appsv1.SchemeGroupVersion.WithResource("statefulsets"), "shop-production", "api")
	if err != nil {
		t.Fatal(err)
	}
	return *obj.(*appsv1.StatefulSet).Spec.Replicas
}

// crashes has the release's replica stop again and again once it's applied, as its controller would report.
func (h *held) crashes(number string) {
	h.stuck = []string{number}
	h.c.PrependReactor("patch", "statefulsets", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if !strings.Contains(string(a.(k8stesting.PatchAction).GetPatch()), fmt.Sprintf("%q:%q", releaseAnnotation, number)) {
			return false, nil, nil
		}
		return false, nil, h.c.Tracker().Add(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "api-0", Namespace: "shop-production", UID: "of-v5",
			Labels: map[string]string{serviceLabel: h.svc.ID.String()}, Annotations: map[string]string{releaseAnnotation: number}},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "api", RestartCount: 3,
				LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 1}}}}}})
	})
}

func (h *held) event(t *testing.T) string {
	t.Helper()
	list, err := h.store.Events(h.ctx, h.svc.ID, 1)
	if err != nil || len(list) == 0 {
		t.Fatalf("%d events, %v", len(list), err)
	}
	return list[0].Message
}

// Moving volumes is a change like any other, which can be discarded until a deploy makes it
func TestStageMove(t *testing.T) {
	h := newHeld(t)
	want := []StagedChange{{What: ChangedNode, Kind: Changed, Name: "w-2"}}
	if svc := h.toW2(t); !svc.Staged || !slices.Equal(svc.Changes, want) || svc.MoveTo == nil || svc.MoveTo.Name != "w-2" {
		t.Errorf("staged %+v, to %+v", svc.Changes, svc.MoveTo)
	}
	list, err := h.store.Discard(h.ctx, h.svc.ProjectID, []Discard{{Service: h.svc.ID, Changes: []string{"node"}}})
	if err != nil || list[0].Staged || list[0].MoveTo != nil {
		t.Errorf("discarded: %+v, %v", list, err)
	}
	h.toW2(t)
	// Where they are is no move
	if svc, err := h.store.MoveVolumes(h.ctx, h.svc.ID, h.nodes["w-1"]); err != nil || svc.Staged {
		t.Errorf("staying: %+v, %v", svc.Changes, err)
	}
	if _, err := h.store.MoveVolumes(h.ctx, h.svc.ID, uuid.New()); !slices.Equal(fields(err), []string{"nodeId"}) {
		t.Errorf("to a node it hasn't: %v", err)
	}
	if _, err := h.store.MoveVolumes(h.ctx, uuid.New(), h.nodes["w-2"]); !errors.Is(err, ErrNotFound) {
		t.Errorf("of no service: %v", err)
	}

	// On its way, it's staged no more, and another node is
	h.toW2(t)
	queued, err := h.store.Deploy(h.ctx, []uuid.UUID{h.svc.ID})
	if err != nil || queued[0].MoveTo == nil || queued[0].MoveTo.Name != "w-2" {
		t.Fatalf("queued %+v, %v", queued, err)
	}
	if svc, _ := h.store.Get(h.ctx, h.svc.ID); svc.Staged {
		t.Errorf("staged on its way: %+v", svc.Changes)
	}
	// Cancelled before it moved anything, it's to deploy again
	if _, err := h.store.Cancel(h.ctx, queued[0].ID); err != nil {
		t.Fatal(err)
	}
	if svc, _ := h.store.Get(h.ctx, h.svc.ID); !slices.Equal(svc.Changes, want) {
		t.Errorf("after it's cancelled: %+v", svc.Changes)
	}
}

// The service stops while its volumes move, and runs where they are from then on, whichever release it goes back to
func TestDeployMoves(t *testing.T) {
	h := newHeld(t)
	h.toW2(t)
	stopped := int32(-1)
	h.volumes.moves = func(ctx context.Context, m volumes.Move) error {
		stopped = h.replicas(t)
		return h.arrives(ctx, m)
	}
	h.volumes.made = nil
	h.deploy(t, ReleaseLive)
	svc, _ := h.store.Get(h.ctx, h.svc.ID)
	if stopped != 0 || h.replicas(t) != 1 || svc.Volumes[0].NodeName != "w-2" || svc.Staged || h.volumes.swept != 1 {
		t.Errorf("ran %d while it moved and %d after, on %s, staged %+v, swept %d times", stopped, h.replicas(t), svc.Volumes[0].NodeName, svc.Changes, h.volumes.swept)
	}
	// Made ready once, there
	if !slices.Equal(h.volumes.made, []uuid.UUID{h.volume}) {
		t.Errorf("made ready %v", h.volumes.made)
	}
	if got := h.event(t); got != "Deployed v2. Its data is on w-2 now." {
		t.Errorf("event %q", got)
	}

	// v1 ran on w-1, whose data isn't there any more
	h.volumes.moves = func(context.Context, volumes.Move) error { return errors.New("moved again") }
	again, err := h.store.Redeploy(h.ctx, svc.Live.ID)
	if err != nil || again.MoveTo != nil {
		t.Fatalf("redeploying: %+v, %v", again, err)
	}
	if err := h.d.deploy(h.ctx, again.ID); err != nil {
		t.Fatal(err)
	}
	h.release(t, again.ID, ReleaseLive)
}

// A move that can't be made leaves the service as it was: running throughout when that shows before, or started again
func TestMoveGoesBack(t *testing.T) {
	h := newHeld(t)
	h.toW2(t)
	h.volumes.stays = &volumes.Error{Reason: "Its data can't move to w-2, which isn't Ready."}
	if r := h.deploy(t, ReleaseFailed); r.Reason != "Its data can't move to w-2, which isn't Ready." || h.replicas(t) != 1 {
		t.Errorf("reason %q, runs %d", r.Reason, h.replicas(t))
	}
	if n := jobsQueued(t, h.pool, DeployArgs{}.Kind()); n != 2 {
		t.Errorf("%d deploys were queued, want none to put back what never stopped", n)
	}

	h.volumes.stays = nil
	h.volumes.moves = func(context.Context, volumes.Move) error {
		return &volumes.Error{Reason: "Velrod couldn't copy API data from w-1 to w-2: tar: ./rows: Cannot write: No space left on device."}
	}
	r := h.deploy(t, ReleaseFailed)
	svc, _ := h.store.Get(h.ctx, h.svc.ID)
	if !strings.Contains(r.Reason, "No space left on device") || h.replicas(t) != 1 || svc.Live.Number != 1 || svc.Volumes[0].NodeName != "w-1" {
		t.Errorf("reason %q, runs %d of v%d on %s", r.Reason, h.replicas(t), svc.Live.Number, svc.Volumes[0].NodeName)
	}
	if len(svc.Changes) != 1 || svc.Changes[0].ID() != "node" {
		t.Errorf("still to deploy: %+v", svc.Changes)
	}

	// Cancelled as it copies, which ends the copy
	h.volumes.moves = func(ctx context.Context, m volumes.Move) error {
		if _, err := h.store.Cancel(h.ctx, m.Release); err != nil {
			t.Error(err)
		}
		<-ctx.Done()
		return ctx.Err()
	}
	h.deploy(t, ReleaseCancelled)
	if h.replicas(t) != 1 {
		t.Errorf("runs %d once it's cancelled", h.replicas(t))
	}

	// Its replica doesn't start there: v1 runs with its data where that is now
	h.volumes.moves, h.volumes.made = h.arrives, nil
	h.crashes("5")
	before := time.Now()
	h.deploy(t, ReleaseFailed)
	svc, _ = h.store.Get(h.ctx, h.svc.ID)
	if svc.Live.Number != 1 || svc.Volumes[0].NodeName != "w-2" || svc.Staged || len(h.volumes.made) != 2 {
		t.Errorf("v%d live on %s, staged %+v, made ready %d times", svc.Live.Number, svc.Volumes[0].NodeName, svc.Changes, len(h.volumes.made))
	}
	if got := h.event(t); !strings.HasPrefix(got, "v5 failed: ") || !strings.HasSuffix(got, " Its data is on w-2 now.") {
		t.Errorf("event %q", got)
	}

	// A cluster rolled back to before the move has its data on w-1 still, though what's live went so long ago
	for _, c := range []struct {
		since time.Time
		want  int
	}{{time.Now(), 5}, {before, 6}} {
		if err := h.store.undone(h.ctx, svc.Environment.ClusterID, c.since, time.Now()); err != nil {
			t.Fatal(err)
		}
		if got, _ := h.store.Get(h.ctx, h.svc.ID); got.Latest.Number != c.want || got.Latest.PutsBack != (c.want == 6) {
			t.Errorf("rolled back to %s, latest is v%d, want v%d", c.since, got.Latest.Number, c.want)
		}
	}
}
