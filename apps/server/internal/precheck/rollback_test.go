package precheck

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/rollback"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

func TestRollbackOfTheChecks(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	rollbacks := rollback.NewStore(pool)
	c := createCluster(t, pool, "prod")
	cp, worker := c.Nodes[0], c.Nodes[1]
	key := newSigner(t).PublicKey()
	for _, n := range c.Nodes {
		if err := nodes.RecordHostKey(ctx, pool, n.ID, key); err != nil {
			t.Fatal(err)
		}
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.StartRollback(ctx, c.ID, true); err != ErrNoRun {
		t.Errorf("StartRollback before any check: err = %v, want ErrNoRun", err)
	}

	// Two runs that fixed things, the older with a fix that can't be undone, the newer with one that never ran
	swap := RunFix{NodeID: worker.ID, Check: "swap", Title: "Swap", Ran: true, Fix: Fix{Commands: []string{"swapoff -a"}, Undo: []string{"swapon -a"}}}
	packages := RunFix{NodeID: worker.ID, Check: "packages", Title: "Package manager", Ran: true,
		Fix: Fix{Commands: []string{"dpkg --configure -a"}, Irreversible: "It can't be."}}
	clock := RunFix{NodeID: cp.ID, Check: "clock", Title: "Clock", Ran: true, Fix: Fix{Commands: []string{"timedatectl set-ntp true"}, Undo: []string{"timedatectl set-ntp false"}}}
	forwarding := RunFix{NodeID: worker.ID, Check: "forwarding", Title: "IPv4 forwarding", Ran: true,
		Fix: Fix{Commands: []string{"sysctl -p f"}, Undo: []string{"rm -f f"}}}
	identity := RunFix{NodeID: worker.ID, Check: "identity", Title: "Unique identity", Fix: Fix{Commands: []string{"x"}, Undo: []string{"y"}}}
	exec(`INSERT INTO precheck_runs (cluster_id, status, fixes, created_at) VALUES ($1, 'done', $2, now() - interval '1 minute')`, c.ID, []RunFix{swap, packages})
	exec(`INSERT INTO precheck_runs (cluster_id, status, fixes) VALUES ($1, 'done', $2)`, c.ID, []RunFix{clock, forwarding, identity})

	// Newest first, and only those that ran
	applied, err := store.AppliedFixes(ctx, c.ID)
	var titles []string
	for _, a := range applied {
		titles = append(titles, a.Title)
	}
	if err != nil || !slices.Equal(titles, []string{"IPv4 forwarding", "Clock", "Package manager", "Swap"}) {
		t.Errorf("AppliedFixes = %v, %v", titles, err)
	}
	if ok, why := applied[2].Undoable(); ok || why != "It can't be." {
		t.Errorf("the package fix is undoable: %v %q", ok, why)
	}

	// Each undo is given as a fix of its undo commands; the worker's swap can't be undone the first time
	var mu sync.Mutex
	var undone [][]string
	failSwap := true
	rw := NewRollbackWorker(NewStore(pool, nil), clusters.NewStore(pool), signerFunc(func() (ssh.Signer, error) { return newSigner(t), nil }))
	rw.undo = func(_ context.Context, _ ssh.Signer, _ clusters.Cluster, known map[uuid.UUID]ssh.PublicKey, undo []RunFix, _ Logger) Applied {
		mu.Lock()
		defer mu.Unlock()
		var titles []string
		var done []int
		for i, u := range undo {
			titles = append(titles, u.Title+": "+strings.Join(u.Fix.Commands, "; "))
			if !(failSwap && u.Check == "swap") {
				done = append(done, i)
			}
		}
		undone = append(undone, titles)
		return Applied{Ran: done, Done: done}
	}
	next := workWith(t, pool, func(workers *river.Workers) { river.AddWorker(workers, rw) })

	r, err := store.StartRollback(ctx, c.ID, true)
	if err != nil || r.Step != rollback.StepChecks || !r.UndoFixes {
		t.Fatalf("StartRollback = %+v, %v", r, err)
	}
	if kind := next(); kind != river.EventKindJobCompleted {
		t.Fatalf("rollback ended as %s", kind)
	}
	if latest, err := rollbacks.Latest(ctx, c.ID); err != nil || latest.Status != rollback.Failed || latest.Error != "Rollback failed on worker-1." {
		t.Errorf("Latest = %+v, %v", latest, err)
	}
	if want := []string{"IPv4 forwarding: rm -f f", "Clock: timedatectl set-ntp false", "Swap: swapon -a"}; !slices.Equal(undone[0], want) {
		t.Errorf("undid %v, want %v", undone[0], want)
	}
	// What's undone is recorded, so the next try undoes the rest; the checks stay until then
	if applied, err := store.AppliedFixes(ctx, c.ID); err != nil || len(applied) != 2 || applied[0].Title != "Package manager" || applied[1].Title != "Swap" {
		t.Errorf("left = %+v, %v", applied, err)
	}
	if _, err := store.Latest(ctx, c.ID); err != nil {
		t.Errorf("the checks went with a failed rollback: %v", err)
	}
	lines, err := rollbacks.Logs(ctx, r.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var log []string
	for _, l := range lines {
		log = append(log, string(l.Level)+" "+l.Message)
	}
	for _, line := range []string{"warning Keeping the fix for Package manager, which can't be undone: It can't be.", "info Undoing 3 fixes, newest first.",
		"error Rollback failed on worker-1."} {
		if !slices.Contains(log, line) {
			t.Errorf("log lacks %q:\n%s", line, strings.Join(log, "\n"))
		}
	}

	failSwap = false
	if _, err := store.StartRollback(ctx, c.ID, true); err != nil {
		t.Fatal(err)
	}
	if kind := next(); kind != river.EventKindJobCompleted {
		t.Fatalf("rollback ended as %s", kind)
	}
	if len(undone) != 2 || !slices.Equal(undone[1], []string{"Swap: swapon -a"}) {
		t.Errorf("the second try undid %v", undone)
	}
	if latest, err := rollbacks.Latest(ctx, c.ID); err != nil || latest.Status != rollback.Done {
		t.Errorf("Latest = %+v, %v", latest, err)
	}
	// As if the nodes were never checked
	if _, err := store.Latest(ctx, c.ID); err != ErrNoRun {
		t.Errorf("the checks are left: %v", err)
	}
	// Velrod still knows the nodes by the keys it recorded
	if known, err := nodes.HostKeys(ctx, pool, c.ID); err != nil || len(known) != 2 {
		t.Errorf("host keys = %v, %v", known, err)
	}

	// Kept, the fixes aren't touched
	exec(`INSERT INTO precheck_runs (cluster_id, status, fixes) VALUES ($1, 'done', $2)`, c.ID, []RunFix{swap})
	if _, err := store.StartRollback(ctx, c.ID, false); err != nil {
		t.Fatal(err)
	}
	if kind := next(); kind != river.EventKindJobCompleted {
		t.Fatalf("rollback ended as %s", kind)
	}
	if _, err := store.Latest(ctx, c.ID); err != ErrNoRun || len(undone) != 2 {
		t.Errorf("checks %v, undone %v", err, undone)
	}
}

func TestRollbackOfTheChecksWaits(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	c := createCluster(t, pool, "prod")
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO precheck_runs (cluster_id, status) VALUES ($1, 'running')`, c.ID)
	if _, err := store.StartRollback(ctx, c.ID, false); err != scope.ErrChecking {
		t.Errorf("during a check: err = %v, want scope.ErrChecking", err)
	}
	exec(`UPDATE precheck_runs SET status = 'done'`)
	exec(`INSERT INTO setup_runs (cluster_id, status) VALUES ($1, 'running')`, c.ID)
	if _, err := store.StartRollback(ctx, c.ID, false); err != scope.ErrSettingUp {
		t.Errorf("during a setup: err = %v, want scope.ErrSettingUp", err)
	}
	// A setup rests on the checks, so it's rolled back first
	exec(`UPDATE setup_runs SET status = 'done'`)
	if _, err := store.StartRollback(ctx, c.ID, false); err != ErrSetUp {
		t.Errorf("with a setup: err = %v, want ErrSetUp", err)
	}
	exec(`DELETE FROM setup_runs`)
	exec(`INSERT INTO rollbacks (cluster_id, step, status) VALUES ($1, 'setup', 'running')`, c.ID)
	if _, err := store.StartRollback(ctx, c.ID, false); err != scope.ErrRollingBack {
		t.Errorf("during another rollback: err = %v, want scope.ErrRollingBack", err)
	}
	if _, err := store.StartRollback(ctx, uuid.New(), false); err != ErrClusterNotFound {
		t.Errorf("an unknown cluster: err = %v", err)
	}
}
