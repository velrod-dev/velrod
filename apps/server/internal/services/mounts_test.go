package services

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/velrod-dev/velrod/apps/server/internal/validation"
	"github.com/velrod-dev/velrod/apps/server/internal/volumes"
)

// fields are the fields a validation error names, nil for another error.
func fields(err error) (out []string) {
	if invalid, ok := errors.AsType[*validation.Error](err); ok {
		for _, f := range invalid.Fields {
			out = append(out, f.Field)
		}
	}
	return out
}

func TestVolumesInADraft(t *testing.T) {
	store, pool, ctx := newStore(t)
	shop := project(t, pool, "shop")
	settings := web("nginx:1.29")
	settings.Replicas = 2
	if _, err := store.Create(ctx, shop, New{Name: "Two", Settings: settings, Volumes: []volumes.New{{Path: "/data"}}}); !slices.Equal(fields(err), []string{"settings.replicas"}) {
		t.Errorf("two replicas on one volume: %v", err)
	}
	if _, err := store.Create(ctx, shop, New{Name: "Same", Settings: web("nginx:1.29"), Volumes: []volumes.New{{Path: "/data"}, {Path: "/data/"}}}); !slices.Equal(fields(err), []string{"volumes[1].path"}) {
		t.Errorf("two volumes at one path: %v", err)
	}
	if all, _ := store.volumes.List(ctx); len(all) != 0 {
		t.Errorf("what was refused left %d volumes", len(all))
	}

	svc, err := store.Create(ctx, shop, New{Name: "Files", Settings: settings})
	if err != nil {
		t.Fatal(err)
	}
	// With its first volume it runs one replica
	svc, err = store.AddVolume(ctx, svc.ID, volumes.New{Path: "/data"})
	if err != nil || len(svc.Settings.Mounts) != 1 || svc.Settings.Replicas != 1 || !svc.Staged {
		t.Fatalf("with a volume: %+v, %v", svc.Settings, err)
	}
	if v := svc.Volumes[0]; v.Name != "Files data" || v.Made || v.NodeID != nil || !strings.HasPrefix(v.Claim, "files-") {
		t.Errorf("the volume %+v", v)
	}
	if _, err := store.AddVolume(ctx, svc.ID, volumes.New{Path: "/data"}); !slices.Equal(fields(err), []string{"path"}) {
		t.Errorf("another at its path: %v", err)
	}
	if svc, err = store.AddVolume(ctx, svc.ID, volumes.New{Path: "/more"}); err != nil || svc.Volumes[1].Name != "Files data 2" {
		t.Fatalf("a second: %+v, %v", svc.Volumes, err)
	}

	// Settings from a form opened before it had any leave them as they are
	stale := settings
	stale.Replicas, stale.Memory = 1, 1024
	if svc, err = store.Update(ctx, svc.ID, Change{Settings: &stale}); err != nil || len(svc.Settings.Mounts) != 2 || svc.Settings.Memory != 1024 {
		t.Errorf("after a stale form: %+v, %v", svc.Settings, err)
	}
	if _, err = store.Update(ctx, svc.ID, Change{Settings: &settings}); !slices.Equal(fields(err), []string{"settings.replicas"}) {
		t.Errorf("two replicas again: %v", err)
	}

	first, second := svc.Settings.Mounts[0].Volume, svc.Settings.Mounts[1].Volume
	if svc, err = store.Mount(ctx, svc.ID, first, "/files"); err != nil || svc.Settings.Mounts[0] != (volumes.Mount{Volume: first, Path: "/files"}) {
		t.Errorf("moved: %+v, %v", svc.Settings.Mounts, err)
	}
	if svc, err = store.Unmount(ctx, svc.ID, second); err != nil || len(svc.Settings.Mounts) != 1 || len(svc.Volumes) != 2 {
		t.Errorf("unmounted: %+v, %v", svc, err)
	}
	if _, err := store.Unmount(ctx, svc.ID, second); !errors.Is(err, ErrVolumeNotFound) {
		t.Errorf("unmounted twice: %v", err)
	}
	if _, err := store.Mount(ctx, svc.ID, uuid.New(), "/x"); !errors.Is(err, ErrVolumeNotFound) {
		t.Errorf("mounting one that isn't its: %v", err)
	}
	// What it mounts can't be deleted, and what it doesn't can
	if _, err := store.volumes.Delete(ctx, first); !errors.Is(err, volumes.ErrMounted) {
		t.Errorf("deleting one that's mounted: %v", err)
	}
	if v, err := store.volumes.Delete(ctx, second); err != nil || !v.Deleting {
		t.Errorf("deleting one that isn't: %+v, %v", v, err)
	}
	if _, err := store.Mount(ctx, svc.ID, second, "/more"); !errors.Is(err, ErrVolumeNotFound) {
		t.Errorf("mounting one that's being deleted: %v", err)
	}
}

// Adding a volume waits for a cluster that's being deleted, holding nothing the deletion waits for
func TestAddingAVolumeWaitsForItsCluster(t *testing.T) {
	store, pool, ctx := newStore(t)
	svc, err := store.Create(ctx, project(t, pool, "shop"), New{Name: "Files", Settings: web("nginx:1.29")})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT 1 FROM clusters WHERE id = $1 FOR UPDATE`, svc.Environment.ClusterID); err != nil {
		t.Fatal(err)
	}
	added := make(chan error, 2)
	go func() {
		_, err := store.AddVolume(ctx, svc.ID, volumes.New{Path: "/data"})
		added <- err
	}()
	go func() {
		_, err := store.Create(ctx, svc.ProjectID, New{Name: "More", Settings: web("nginx:1.29"), Volumes: []volumes.New{{Path: "/data"}}})
		added <- err
	}()
	// Until both wait for the lock
	for waiting := 0; waiting < 2; time.Sleep(5 * time.Millisecond) {
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM clusters WHERE id = $1`, svc.Environment.ClusterID); err != nil {
		t.Fatalf("deleting the cluster: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := <-added; !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrProjectNotFound) {
			t.Errorf("once it's gone: %v", err)
		}
	}
}

// A service that's deleted leaves its volumes for another to take, unless they go with it
func TestVolumesOutliveTheirService(t *testing.T) {
	store, pool, ctx := newStore(t)
	shop := project(t, pool, "shop")
	create := func(name string, n ...volumes.New) Service {
		t.Helper()
		svc, err := store.Create(ctx, shop, New{Name: name, Settings: web("nginx:1.29"), Volumes: n})
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	gone := func(svc Service, withVolumes bool) {
		t.Helper()
		if _, err := store.Delete(ctx, svc.ID, withVolumes); err != nil {
			t.Fatal(err)
		}
		if err := store.forget(ctx, svc.Environment.ClusterID, svc.ID); err != nil {
			t.Fatal(err)
		}
	}
	made := func(svc Service) uuid.UUID {
		t.Helper()
		id := svc.Settings.Mounts[0].Volume
		if _, err := pool.Exec(ctx, `UPDATE volumes SET made_at = now() WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
		return id
	}

	// One no deploy made holds nothing to keep
	gone(create("Never", volumes.New{Path: "/data"}), false)
	files := create("Files", volumes.New{Path: "/data"})
	id := made(files)
	if _, err := store.Create(ctx, shop, New{Name: "Thief", Settings: web("nginx:1.29"), Volumes: []volumes.New{{Path: "/data", Kept: &id}}}); !slices.Equal(fields(err), []string{"volumes[0].volumeId"}) {
		t.Errorf("taking another service's volume: %v", err)
	}
	gone(files, false)
	if all, _ := store.volumes.List(ctx); len(all) != 1 || all[0].ID != id || all[0].ServiceID != nil || all[0].Deleting {
		t.Fatalf("after its service went: %+v", all)
	}
	other := project(t, pool, "blog")
	if _, err := store.Create(ctx, other, New{Name: "Far", Settings: web("nginx:1.29"), Volumes: []volumes.New{{Path: "/data", Kept: &id}}}); !slices.Equal(fields(err), []string{"volumes[0].volumeId"}) {
		t.Errorf("taking another project's volume: %v", err)
	}

	taker := create("Files again", volumes.New{Path: "/srv", Kept: &id})
	if v := taker.Volumes; len(v) != 1 || v[0].ID != id || !v[0].Made || v[0].Name != "Files data" {
		t.Errorf("taken: %+v", v)
	}
	gone(taker, true)
	if v, err := store.volumes.Get(ctx, id); err != nil || !v.Deleting || jobsQueued(t, pool, volumes.DeleteArgs{}.Kind()) != 1 {
		t.Errorf("going with its service: %+v, %v", v, err)
	}
}

// An earlier release can't run without the volume it had
func TestRedeployWithoutItsVolume(t *testing.T) {
	l := newLab(t, web("nginx:1.29"))
	svc, err := l.store.AddVolume(l.ctx, l.svc.ID, volumes.New{Path: "/data"})
	if err != nil {
		t.Fatal(err)
	}
	id := svc.Volumes[0].ID
	deploy := func() uuid.UUID {
		t.Helper()
		queued, err := l.store.Deploy(l.ctx, []uuid.UUID{l.svc.ID})
		if err != nil {
			t.Fatal(err)
		}
		if err := l.d.deploy(l.ctx, queued[0].ID); err != nil {
			t.Fatal(err)
		}
		l.release(t, queued[0].ID, ReleaseLive)
		return queued[0].ID
	}
	v1 := deploy()
	if !slices.Equal(l.volumes.made, []uuid.UUID{id}) || l.volumes.need.Memory != DefaultMemory || !l.volumes.need.Runs("amd64") || l.volumes.need.Runs("arm64") || l.volumes.looked != 1 {
		t.Errorf("asked of its volumes: %+v", l.volumes)
	}
	if _, err := l.store.Unmount(l.ctx, l.svc.ID, id); err != nil {
		t.Fatal(err)
	}
	if _, err := l.store.volumes.Delete(l.ctx, id); !errors.Is(err, volumes.ErrMounted) {
		t.Errorf("deleting one the live release mounts: %v", err)
	}
	deploy()
	if _, err := l.store.volumes.Delete(l.ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := l.store.Redeploy(l.ctx, v1); !errors.Is(err, ErrVolumeGone) {
		t.Errorf("redeploying v1: %v", err)
	}
}

// Gaining its first volume, a service goes from a Deployment to a StatefulSet, which starts beside it, and back once it loses
// its last. One that fails on the way leaves what ran
func TestWorkloadFollowsVolumes(t *testing.T) {
	l := newLab(t, web("nginx:1.29"))
	runs := func(want string) {
		t.Helper()
		have := slices.DeleteFunc(objectNames(t, l.c, "shop-production"), func(n string) bool { return !strings.HasSuffix(n, "/api") || n == "Service/api" })
		if !slices.Equal(have, []string{want}) {
			t.Errorf("runs %v, want %s", have, want)
		}
	}
	deploy := func(want ReleaseStatus) uuid.UUID {
		t.Helper()
		queued, err := l.store.Deploy(l.ctx, []uuid.UUID{l.svc.ID})
		if err != nil {
			t.Fatal(err)
		}
		if err := l.d.deploy(l.ctx, queued[0].ID); err != nil {
			t.Fatal(err)
		}
		l.release(t, queued[0].ID, want)
		return queued[0].ID
	}
	deploy(ReleaseLive)
	runs("Deployment/api")

	svc, err := l.store.AddVolume(l.ctx, l.svc.ID, volumes.New{Path: "/data"})
	if err != nil {
		t.Fatal(err)
	}
	// Its volume can't be made, so nothing changes
	l.volumes.err = &volumes.Error{Reason: "No node can take its volume: w-1 isn't Ready."}
	if r := l.release(t, deploy(ReleaseFailed), ReleaseFailed); r.Reason != "No node can take its volume: w-1 isn't Ready." {
		t.Errorf("reason %q", r.Reason)
	}
	runs("Deployment/api")
	l.volumes.err = nil

	// Its replica never comes up: what ran still does
	l.stuck = []string{"3"}
	l.c.PrependReactor("patch", "statefulsets", func(k8stesting.Action) (bool, runtime.Object, error) {
		// As its controller would, once it's applied
		err := l.c.Tracker().Add(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "api-0", Namespace: "shop-production", UID: "of-v3",
			Labels: map[string]string{serviceLabel: l.svc.ID.String()}, Annotations: map[string]string{releaseAnnotation: "3"}},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "api", RestartCount: 3,
				LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 1}}}}}})
		return false, nil, err
	})
	deploy(ReleaseFailed)
	runs("Deployment/api")

	deploy(ReleaseLive)
	runs("StatefulSet/api")
	if _, err := l.store.Unmount(l.ctx, l.svc.ID, svc.Volumes[0].ID); err != nil {
		t.Fatal(err)
	}
	deploy(ReleaseLive)
	runs("Deployment/api")
}

// Going back, what the live release mounts is made sure of too, as the cluster may have lost it, and one that can't be has the
// release put back once it can
func TestGoingBackMakesVolumes(t *testing.T) {
	l := newLab(t, web("nginx:1.29"))
	svc, err := l.store.AddVolume(l.ctx, l.svc.ID, volumes.New{Path: "/data"})
	if err != nil {
		t.Fatal(err)
	}
	id := svc.Volumes[0].ID
	deploy := func(want ReleaseStatus) {
		t.Helper()
		queued, err := l.store.Deploy(l.ctx, []uuid.UUID{l.svc.ID})
		if err != nil {
			t.Fatal(err)
		}
		if err := l.d.deploy(l.ctx, queued[0].ID); err != nil {
			t.Fatal(err)
		}
		l.release(t, queued[0].ID, want)
	}
	deploy(ReleaseLive)
	if _, err := l.store.Unmount(l.ctx, l.svc.ID, id); err != nil {
		t.Fatal(err)
	}
	l.volumes.made, l.stuck = nil, []string{"2"}
	l.c.PrependReactor("patch", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		return false, nil, l.c.Tracker().Add(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "api-x", Namespace: "shop-production", UID: "of-v2",
			Labels: map[string]string{serviceLabel: l.svc.ID.String()}, Annotations: map[string]string{releaseAnnotation: "2"}},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "api", RestartCount: 3,
				LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 1}}}}}})
	})
	deploy(ReleaseFailed)
	if !slices.Equal(l.volumes.made, []uuid.UUID{id}) {
		t.Errorf("going back made %v, want v1's volume", l.volumes.made)
	}
}

// A replica of the service that had a volume before may still be stopping, which another's waits for
func TestLetGo(t *testing.T) {
	v := volumes.Volume{ID: uuid.New(), Claim: "files-1"}
	tg := target{namespace: "shop", service: uuid.New(), volumes: map[uuid.UUID]volumes.Volume{v.ID: v}}
	pod := func(name, service, claim string, phase corev1.PodPhase) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "shop", Labels: map[string]string{serviceLabel: service}}, Status: corev1.PodStatus{Phase: phase},
			Spec: corev1.PodSpec{Volumes: []corev1.Volume{{Name: "v", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim}}}}}}
	}
	other := uuid.NewString()
	c := fake.NewClientset(pod("mine-0", tg.service.String(), v.Claim, corev1.PodRunning), pod("else-0", other, "more-1", corev1.PodRunning),
		pod("over-0", other, v.Claim, corev1.PodSucceeded), pod("old-0", other, v.Claim, corev1.PodRunning))
	now, looks, l := time.Now(), 0, &logged{}
	w := waiter{poll: time.Millisecond, now: func() time.Time { return now }, stop: func() error {
		if looks++; looks == 4 {
			return c.CoreV1().Pods("shop").Delete(t.Context(), "old-0", metav1.DeleteOptions{})
		}
		return nil
	}}
	mounts := volumes.Mounts{{Volume: v.ID, Path: "/data"}}
	if err := letGo(t.Context(), c, tg, mounts, w, l.log); err != nil || looks != 4 {
		t.Errorf("after %d looks: %v", looks, err)
	}
	if !slices.Equal(l.lines, []string{"info: Waiting for old-0, of the service that had its volume before, to stop."}) {
		t.Errorf("log %q", l.lines)
	}
	if err := letGo(t.Context(), c, tg, nil, w, l.log); err != nil {
		t.Errorf("mounting nothing: %v", err)
	}

	// One that never stops fails the deploy, rather than have two write to it
	if err := c.Tracker().Add(pod("old-0", other, v.Claim, corev1.PodRunning)); err != nil {
		t.Fatal(err)
	}
	w.stop = func() error { now = now.Add(letGoTimeout); return nil }
	if err := letGo(t.Context(), c, tg, mounts, w, l.log); !strings.HasPrefix(reasonOf(err, deployFailed), "old-0, of the service that had its volume before, still hasn't stopped.") {
		t.Errorf("one that stays: %v", err)
	}
}

// A StatefulSet waits for good for a replica that never gets ready before it replaces it, so the rollout stops one of another
// release itself, and leaves one that's ready, or on its way out, to Kubernetes
func TestRolloutUnsticks(t *testing.T) {
	owned := func(name string, number int, ready corev1.ConditionStatus) *corev1.Pod {
		p := replica(name, number, "w-1")
		p.UID = "uid-of-" + "v1"
		p.OwnerReferences = []metav1.OwnerReference{{Kind: "StatefulSet", Name: "api", Controller: new(true)}}
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: ready}}
		return p
	}
	for _, tc := range []struct {
		name string
		pod  *corev1.Pod
		runs workloadKind
		goes bool
	}{
		{"another release's that isn't ready", owned("api-0", 1, corev1.ConditionFalse), statefulSets{}, true},
		{"another release's that's ready", owned("api-0", 1, corev1.ConditionTrue), statefulSets{}, false},
		{"its own, still starting", owned("api-0", 2, corev1.ConditionFalse), statefulSets{}, false},
		{"a Deployment's", replica("api-7c9-x", 1, "w-1"), statefulSets{}, false},
		{"beside a Deployment", owned("api-0", 1, corev1.ConditionFalse), deployments{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "shop"}, Spec: appsv1.StatefulSetSpec{Replicas: new(int32(1))},
				Status: appsv1.StatefulSetStatus{Replicas: 1}}
			r, l, _ := newRollout(set, deploymentAt(1, appsv1.DeploymentStatus{Replicas: 2, UpdatedReplicas: 1}), tc.pod)
			r.runsAs = tc.runs
			if done, err := r.check(t.Context()); done || err != nil {
				t.Fatalf("done %v, %v", done, err)
			}
			left, err := r.clients.CoreV1().Pods("shop").List(t.Context(), metav1.ListOptions{})
			if err != nil || (len(left.Items) == 0) != tc.goes {
				t.Errorf("%d Pods left, %v", len(left.Items), err)
			}
			if said := slices.Contains(l.lines, "info: api-0 of v1 isn't ready, so Velrod stopped it for v2 to start."); said != tc.goes {
				t.Errorf("log %q", l.lines)
			}
		})
	}
}

// A service that doesn't mount what it keeps on a node any more runs anywhere, which a replica with no place says
func TestOnlyItsVolumesNodeRunsIt(t *testing.T) {
	folder, disk := volumes.Volume{ID: uuid.New(), NodeName: "w-1"}, volumes.Volume{ID: uuid.New(), Class: "fast"}
	tg := targetOf(Service{Volumes: []volumes.Volume{folder, disk}})
	for want, mounts := range map[string]volumes.Mounts{
		"w-1": {{Volume: disk.ID, Path: "/more"}, {Volume: folder.ID, Path: "/data"}},
		"":    {{Volume: disk.ID, Path: "/more"}},
	} {
		if got := tg.holder(Settings{Mounts: mounts}); got != want {
			t.Errorf("mounting %+v, only %q runs it, want %q", mounts, got, want)
		}
	}
	if got := tg.holder(Settings{}); got != "" {
		t.Errorf("mounting nothing, only %q runs it", got)
	}

	for holder, want := range map[string]string{
		"":    "No node can take it: 0/2 nodes are available.",
		"w-1": "Only w-1 can run it, as its data is there, and it can't now: 0/2 nodes are available.",
	} {
		r, _, now := newRollout()
		r.holder = holder
		p := replica("api-0", 2, "")
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable, Message: "0/2 nodes are available."}}
		if reason, failed := r.fails(t.Context(), p); failed {
			t.Errorf("at once: %s", reason)
		}
		*now = now.Add(unschedulableFor)
		if reason, _ := r.fails(t.Context(), p); reason != want {
			t.Errorf("held by %q: %q", holder, reason)
		}
		// The next Pod has its name, and a minute of its own
		next := p.DeepCopy()
		next.UID = "next"
		if reason, failed := r.fails(t.Context(), next); failed {
			t.Errorf("the next one at once: %s", reason)
		}
	}
}

// The next replica of a StatefulSet has the last one's name, whose restarts aren't its
func TestRestartsAreOfOnePod(t *testing.T) {
	old := replica("api-0", 1, "w-1", corev1.ContainerStatus{Name: "api", RestartCount: 9})
	old.UID = "old"
	r, _, _ := newRollout(old)
	tg := target{namespace: "shop", service: uuid.MustParse(rolloutService)}
	var err error
	if r.before, err = restartsBefore(t.Context(), r.clients, tg); err != nil {
		t.Fatal(err)
	}
	next := replica("api-0", 2, "w-1", corev1.ContainerStatus{Name: "api", RestartCount: 3,
		LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 1}}})
	next.UID = "new"
	if reason, failed := r.fails(t.Context(), next); !failed || !strings.HasPrefix(reason, "It stopped 3 times") {
		t.Errorf("failed %v: %q", failed, reason)
	}
}
