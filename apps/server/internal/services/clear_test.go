package services

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
)

// What a cancelled release leaves on its cluster goes when nothing's live, however long that takes, and nothing else does
func TestClears(t *testing.T) {
	settings := web("nginx:1.29")
	l := newLab(t, settings)
	work := func() error {
		return NewClearWorker(l.d).Work(l.ctx, &river.Job[ClearArgs]{Args: ClearArgs{ServiceID: l.svc.ID}})
	}
	queued := func(want int) {
		t.Helper()
		if got := jobsQueued(t, l.pool, ClearArgs{}.Kind()); got != want {
			t.Fatalf("%d clearings queued, want %d", got, want)
		}
	}
	runs := func(want bool) {
		t.Helper()
		if got := slices.Contains(objectNames(t, l.c, "shop-production"), "Deployment/api"); got != want {
			t.Fatalf("it runs: %v, want %v", got, want)
		}
	}
	cancel := func(id uuid.UUID) {
		t.Helper()
		if _, err := l.store.Cancel(l.ctx, id); err != nil {
			t.Fatal(err)
		}
		l.release(t, id, ReleaseCancelled)
	}
	// leave has the worker stop part way through a release, whose next try can't reach the cluster
	leave := func() uuid.UUID {
		t.Helper()
		l.d.connect = connected{l.c}
		id := l.change(t, settings)
		if err := l.d.deploy(l.cutOff(), id); !errors.Is(err, context.Canceled) {
			t.Fatalf("stopped: %v", err)
		}
		l.d.connect = unreached{}
		if _, ok := errors.AsType[*river.JobSnoozeError](l.d.deploy(l.ctx, id)); !ok {
			t.Fatal("it didn't wait")
		}
		runs(true)
		return id
	}

	// v1 is cancelled while it waits for a cluster that runs some of it already
	v1 := leave()
	cancel(v1)
	queued(1)
	if err := work(); err == nil {
		t.Fatal("cleared a cluster out of reach")
	}
	runs(true)
	// v2, asked for meanwhile, is left to settle it, which failing to reach the cluster doesn't: v1's is still there
	l.d.connect = connected{l.c}
	v2 := l.change(t, settings)
	if err := work(); err != nil {
		t.Fatal(err)
	}
	runs(true)
	l.d.connect = unreached{}
	if err := l.d.deploy(l.ctx, v2); err != nil {
		t.Fatal(err)
	}
	l.release(t, v2, ReleaseFailed)
	queued(2)
	l.d.connect = connected{l.c}
	// What nobody settled, as when v2's job was lost before it could, a sweep does, but for what a job is about to
	sweep := func() {
		t.Helper()
		if err := l.store.SettleAll(l.ctx); err != nil {
			t.Fatal(err)
		}
	}
	sweep()
	queued(2)
	l.exec(t, `UPDATE river.river_job SET state = 'completed', finalized_at = now() WHERE kind = $1`, ClearArgs{}.Kind())
	for range 2 {
		sweep()
	}
	queued(3)
	// Twice, as jobs may be, it's deleted once
	for range 2 {
		if err := work(); err != nil {
			t.Fatal(err)
		}
	}
	if have := objectNames(t, l.c, "shop-production"); len(have) > 0 {
		t.Errorf("left %v", have)
	}
	if said := l.said(v1); count(said, "What it had applied is deleted.") != 1 {
		t.Errorf("log %q", said)
	}
	l.exec(t, `UPDATE river.river_job SET state = 'completed', finalized_at = now() WHERE kind = $1`, ClearArgs{}.Kind())
	sweep()
	queued(3)
	// Rolling the cluster back can bring it back, which clears it once more, as it does where its namespace is gone
	if err := l.d.putBack(l.ctx, l.svc.Environment.ClusterID, time.Now().Add(-time.Hour), time.Now()); err != nil {
		t.Fatal(err)
	}
	queued(4)
	l.d.namespaces = gone{}
	l.d.connect = unreached{}
	if err := work(); err != nil {
		t.Fatal(err)
	}
	l.exec(t, `UPDATE river.river_job SET state = 'completed', finalized_at = now() WHERE kind = $1`, ClearArgs{}.Kind())
	sweep()
	queued(4)
	l.d.namespaces, l.d.connect = prepared{}, connected{l.c}

	// v3 and v4 are cancelled as they deploy, the first by when the cluster won't delete anything
	refuse := true
	l.c.PrependReactor("delete", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		return refuse, nil, errors.New("connection reset by peer")
	})
	var unwanted uuid.UUID
	l.c.PrependReactor("patch", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		if id := unwanted; id != uuid.Nil {
			unwanted = uuid.Nil
			if _, err := l.store.Cancel(l.ctx, id); err != nil {
				t.Error(err)
			}
		}
		return false, nil, nil
	})
	cancelled := func() uuid.UUID {
		t.Helper()
		id := l.change(t, settings)
		unwanted = id
		if err := l.d.deploy(l.ctx, id); err != nil {
			t.Fatal(err)
		}
		l.release(t, id, ReleaseCancelled)
		return id
	}
	v3 := cancelled()
	if said := l.said(v3); count(said, "so it tries again until it has: ") != 1 {
		t.Errorf("log %q", said)
	}
	queued(5)
	if err := work(); err == nil {
		t.Error("cleared what the cluster didn't delete")
	}
	refuse = false
	if err := work(); err != nil {
		t.Fatal(err)
	}
	runs(false)
	cancelled()
	queued(5)
	runs(false)

	// One that failed stays for the person to fix, whatever they cancel before it runs
	l.stuck = []string{"5"}
	v5 := l.change(t, settings)
	if err := l.d.deploy(l.ctx, v5); err != nil {
		t.Fatal(err)
	}
	l.release(t, v5, ReleaseFailed)
	cancel(l.change(t, settings))
	queued(5)
	sweep()
	queued(5)
	if err := work(); err != nil {
		t.Fatal(err)
	}
	runs(true)

	// With one live, that's what goes back on
	l.stuck = nil
	if err := l.d.deploy(l.ctx, l.change(t, settings)); err != nil {
		t.Fatal(err)
	}
	cancel(leave())
	queued(5)
	if got, _ := l.store.Get(l.ctx, l.svc.ID); !got.Latest.PutsBack {
		t.Errorf("latest %+v", got.Latest)
	}

	// Its service being deleted, or gone, there's nothing for it to do, not even log in beside its project's deletion
	l.d.namespaces = nil
	for _, sql := range []string{`UPDATE services SET deleting = true WHERE id = $1`, `DELETE FROM services WHERE id = $1`} {
		l.exec(t, sql, l.svc.ID)
		if err := work(); err != nil {
			t.Errorf("%s: %v", strings.Fields(sql)[0], err)
		}
	}
	runs(true)

	w := NewClearWorker(l.d)
	if opts := (ClearArgs{}).InsertOpts(); w.Timeout(nil) <= operateTimeout || opts.MaxAttempts != jobs.Endless.MaxAttempts {
		t.Errorf("tried %d times, for %s", opts.MaxAttempts, w.Timeout(nil))
	}
}
