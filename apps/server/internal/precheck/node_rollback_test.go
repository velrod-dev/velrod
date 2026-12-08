package precheck

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestNodeRollbackOfTheChecks(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	rollbacks := rollback.NewStore(pool)
	c := createCluster(t, pool, "prod")
	worker := c.Nodes[1]
	exec := func(sql string, args ...any) {
		t.Helper()
		time.Sleep(2 * time.Millisecond)
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	fix := func(node uuid.UUID, check, undo string) RunFix {
		return RunFix{NodeID: node, Check: check, Title: check, Ran: true, Fix: Fix{Commands: []string{"do " + check}, Undo: []string{undo}}}
	}
	// The cluster's own checks fixed worker-1 before its setup
	exec(`INSERT INTO precheck_runs (cluster_id, status, fixes) VALUES ($1, 'done', $2)`, c.ID, []RunFix{fix(worker.ID, "swap", "swapon -a")})
	setUp(t, pool, c)
	w2, w3 := joining(t, pool, c, "w2"), joining(t, pool, c, "w3")
	exec(`INSERT INTO precheck_runs (cluster_id, node_id, status, fixes) VALUES ($1, $2, 'done', $3)`, c.ID, w2, []RunFix{fix(w2, "modules", "rm -f m")})
	exec(`INSERT INTO precheck_runs (cluster_id, node_id, status, fixes) VALUES ($1, $2, 'done', $3)`, c.ID, w2, []RunFix{fix(w2, "forwarding", "rm -f f")})
	exec(`INSERT INTO precheck_runs (cluster_id, node_id, status, fixes) VALUES ($1, $2, 'done', $3)`, c.ID, w3, []RunFix{fix(w3, "clock", "timedatectl set-ntp false")})

	// A node's fixes are its own runs', newest first
	applied, err := store.AppliedNodeFixes(ctx, w2)
	if err != nil || len(applied) != 2 || applied[0].Check != "forwarding" || applied[1].Check != "modules" {
		t.Errorf("AppliedNodeFixes(w2) = %+v, %v", applied, err)
	}
	if _, err := store.AppliedNodeFixes(ctx, uuid.New()); !errors.Is(err, ErrNodeNotFound) {
		t.Errorf("AppliedNodeFixes of an unknown node: err = %v", err)
	}

	// w3's undo fails the first time
	var mu sync.Mutex
	undone := map[uuid.UUID][]string{}
	failW3 := true
	rw := NewRollbackWorker(NewStore(pool, nil), clusters.NewStore(pool), signerFunc(func() (ssh.Signer, error) { return newSigner(t), nil }))
	rw.undo = func(_ context.Context, _ ssh.Signer, _ clusters.Cluster, _ map[uuid.UUID]ssh.PublicKey, undo []RunFix, _ Logger) Applied {
		mu.Lock()
		defer mu.Unlock()
		var done []int
		for i, u := range undo {
			undone[u.NodeID] = append(undone[u.NodeID], strings.Join(u.Fix.Commands, "; "))
			if !(failW3 && u.NodeID == w3) {
				done = append(done, i)
			}
		}
		return Applied{Ran: done, Done: done}
	}
	next := workWith(t, pool, func(workers *river.Workers) { river.AddWorker(workers, rw) })

	// Nodes roll back side by side, each once at a time
	r2, err := store.StartNodeRollback(ctx, w2, true)
	if err != nil || r2.NodeID == nil || *r2.NodeID != w2 || r2.Step != rollback.StepChecks || !r2.UndoFixes {
		t.Fatalf("StartNodeRollback(w2) = %+v, %v", r2, err)
	}
	r3, err := store.StartNodeRollback(ctx, w3, true)
	if err != nil {
		t.Fatalf("StartNodeRollback(w3) beside w2's: %v", err)
	}
	if _, err := store.StartNodeRollback(ctx, w2, true); !errors.Is(err, scope.ErrRollingBack) {
		t.Errorf("w2 again: err = %v, want scope.ErrRollingBack", err)
	}
	for range 2 {
		if kind := next(); kind != river.EventKindJobCompleted {
			t.Fatalf("rollback ended as %s", kind)
		}
	}
	if !slices.Equal(undone[w2], []string{"rm -f f", "rm -f m"}) || !slices.Equal(undone[w3], []string{"timedatectl set-ntp false"}) || len(undone[worker.ID]) > 0 {
		t.Errorf("undid %v; want w2's newest first and w3's, and none of the cluster's", undone)
	}
	if got, err := rollbacks.LatestNode(ctx, w2); err != nil || got.ID != r2.ID || got.Status != rollback.Done {
		t.Errorf("LatestNode(w2) = %+v, %v", got, err)
	}
	if got, err := rollbacks.LatestNode(ctx, w3); err != nil || got.ID != r3.ID || got.Status != rollback.Failed || got.Error != "Rollback failed on w3." {
		t.Errorf("LatestNode(w3) = %+v, %v", got, err)
	}
	if _, err := rollbacks.LatestNode(ctx, worker.ID); !errors.Is(err, rollback.ErrNone) {
		t.Errorf("LatestNode of a node never rolled back on its own: err = %v, want ErrNone", err)
	}
	if _, err := rollbacks.LatestNode(ctx, uuid.New()); !errors.Is(err, rollback.ErrNodeNotFound) {
		t.Errorf("LatestNode of an unknown node: err = %v, want ErrNodeNotFound", err)
	}
	if _, err := rollbacks.Latest(ctx, c.ID); !errors.Is(err, rollback.ErrNone) {
		t.Errorf("the cluster's latest rollback: err = %v, want ErrNone, as only nodes were", err)
	}

	// w2's checks are gone, w3's stay until its fix is undone, and the cluster's are untouched
	if _, err := store.LatestNode(ctx, w2); !errors.Is(err, ErrNoRun) {
		t.Errorf("w2's checks are left: %v", err)
	}
	if _, err := store.LatestNode(ctx, w3); err != nil {
		t.Errorf("w3's checks went with a failed rollback: %v", err)
	}
	if left, err := store.AppliedFixes(ctx, c.ID); err != nil || len(left) != 2 || left[0].NodeID != w3 || left[1].NodeID != worker.ID {
		t.Errorf("the cluster's fixes left = %+v, %v; want w3's and worker-1's", left, err)
	}
	got, err := nodes.NewStore(pool).InCluster(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]nodes.Status{"cp-1": nodes.StatusSetUp, "worker-1": nodes.StatusSetUp, "w2": nodes.StatusNotChecked, "w3": nodes.StatusRollbackFailed}
	for _, n := range got {
		if n.Status != want[n.Name] {
			t.Errorf("%s is %s, want %s", n.Name, n.Status, want[n.Name])
		}
	}
	lines, err := rollbacks.Logs(ctx, r2.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if last := lines[len(lines)-1]; last.Message != "Finished: w2's checks are removed, as if they never ran." {
		t.Errorf("w2's rollback ends with %q", last.Message)
	}

	// Trying again undoes what's left; keeping the fixes touches none
	failW3 = false
	if _, err := store.StartNodeRollback(ctx, w3, false); err != nil {
		t.Fatal(err)
	}
	if kind := next(); kind != river.EventKindJobCompleted {
		t.Fatalf("rollback ended as %s", kind)
	}
	if len(undone[w3]) != 1 {
		t.Errorf("keeping the fixes undid %v", undone[w3])
	}
	if _, err := store.LatestNode(ctx, w3); !errors.Is(err, ErrNoRun) {
		t.Errorf("w3's checks are left: %v", err)
	}
	r3, err = rollbacks.LatestNode(ctx, w3)
	if err != nil {
		t.Fatal(err)
	}
	lines, err = rollbacks.Logs(ctx, r3.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(lines, func(l LogLine) bool { return l.Message == "Keeping the fixes Velrod ran on w3, as asked." }) {
		t.Errorf("w3's log doesn't say the fixes are kept: %+v", lines)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestNodeRollbackOfTheChecksWaits(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	c := createCluster(t, pool, "prod")
	cp := c.Nodes[0].ID
	setUp(t, pool, c)
	w2, w3 := joining(t, pool, c, "w2"), joining(t, pool, c, "w3")
	exec := func(sql string, args ...any) {
		t.Helper()
		time.Sleep(2 * time.Millisecond)
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(node uuid.UUID, want error, when string) {
		t.Helper()
		if _, err := store.StartNodeRollback(ctx, node, false); !errors.Is(err, want) {
			t.Errorf("%s: err = %v, want %v", when, err, want)
		}
	}
	expect(uuid.New(), ErrNodeNotFound, "an unknown node")
	expect(w2, ErrNoRun, "a node not checked on its own")
	expect(cp, ErrNoRun, "a node checked with its cluster")

	exec(`INSERT INTO precheck_runs (cluster_id, node_id, status) VALUES ($1, $2, 'running')`, c.ID, w2)
	expect(w2, scope.ErrChecking, "while the node is checked")
	exec(`UPDATE precheck_runs SET status = 'done'`)
	exec(`INSERT INTO precheck_runs (cluster_id, status) VALUES ($1, 'running')`, c.ID)
	expect(w2, scope.ErrChecking, "while the whole cluster is checked")
	exec(`UPDATE precheck_runs SET status = 'done'`)
	exec(`INSERT INTO setup_runs (cluster_id, node_id, status) VALUES ($1, $2, 'running')`, c.ID, w2)
	expect(w2, scope.ErrSettingUp, "while the node is set up")
	exec(`UPDATE setup_runs SET status = 'done' WHERE node_id = $1`, w2)
	exec(`INSERT INTO setup_stages (run_id, node_id, stage, position, status) SELECT id, $1, 'packages', 0, 'done' FROM setup_runs WHERE node_id = $1`, w2)
	expect(w2, ErrNodeSetUp, "once the node has a setup, which rests on its checks")
	exec(`DELETE FROM setup_runs WHERE node_id = $1`, w2)

	// Another node's rollback goes on beside it; the cluster's holds it back
	exec(`INSERT INTO rollbacks (cluster_id, node_id, step) VALUES ($1, $2, 'checks')`, c.ID, w3)
	expect(w2, nil, "beside w3's rollback")
	exec(`UPDATE rollbacks SET status = 'done'`)
	exec(`INSERT INTO rollbacks (cluster_id, step) VALUES ($1, 'setup')`, c.ID)
	expect(w2, scope.ErrRollingBack, "while the whole cluster is rolled back")

	// And the whole cluster's waits for any node's
	exec(`UPDATE rollbacks SET status = 'done'`)
	exec(`INSERT INTO rollbacks (cluster_id, node_id, step) VALUES ($1, $2, 'checks')`, c.ID, w3)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := rollback.Insert(ctx, tx, scope.Scope{Cluster: c.ID}, rollback.StepSetup, false, false); !errors.Is(err, scope.ErrRollingBack) {
		t.Errorf("the whole cluster's while w3's runs: err = %v, want ErrActive", err)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestRemovingAWorkerUndoesTheFixesOnIt(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	c := createCluster(t, pool, "prod")
	cp, worker := c.Nodes[0], c.Nodes[1]
	fix := func(node uuid.UUID, check, undo string) RunFix {
		return RunFix{NodeID: node, Check: check, Title: check, Ran: true, Fix: Fix{Commands: []string{"do " + check}, Undo: []string{undo}}}
	}
	// The cluster's own checks fixed both nodes
	if _, err := pool.Exec(ctx, `INSERT INTO precheck_runs (cluster_id, status, fixes) VALUES ($1, 'done', $2)`, c.ID,
		[]RunFix{fix(cp.ID, "clock", "timedatectl set-ntp false"), fix(worker.ID, "swap", "swapon -a")}); err != nil {
		t.Fatal(err)
	}
	// A worker set up with its cluster has the fixes its cluster's checks ran on it
	applied, err := store.AppliedNodeFixes(ctx, worker.ID)
	if err != nil || len(applied) != 1 || applied[0].Check != "swap" {
		t.Errorf("AppliedNodeFixes(worker-1) = %+v, %v", applied, err)
	}

	var undone []RunFix
	rw := NewRollbackWorker(NewStore(pool, nil), clusters.NewStore(pool), signerFunc(func() (ssh.Signer, error) { return newSigner(t), nil }))
	rw.undo = func(_ context.Context, _ ssh.Signer, _ clusters.Cluster, _ map[uuid.UUID]ssh.PublicKey, undo []RunFix, _ Logger) Applied {
		undone = append(undone, undo...)
		done := make([]int, len(undo))
		for i := range undo {
			done[i] = i
		}
		return Applied{Ran: done, Done: done}
	}
	next := workWith(t, pool, func(workers *river.Workers) { river.AddWorker(workers, rw) })

	// The last step of removing it, as deletion and the rollback of its setup queue it
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r, err := rollback.Insert(ctx, tx, scope.Scope{Cluster: c.ID, Node: &worker.ID}, rollback.StepChecks, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inserter.InsertTx(ctx, tx, RollbackArgs{RollbackID: r.ID}, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if kind := next(); kind != river.EventKindJobCompleted {
		t.Fatalf("rollback ended as %s", kind)
	}
	if len(undone) != 1 || undone[0].NodeID != worker.ID || undone[0].Fix.Commands[0] != "swapon -a" {
		t.Errorf("undid %+v; want worker-1's swap alone", undone)
	}
	if _, err := nodes.NewStore(pool).Get(ctx, worker.ID); !errors.Is(err, nodes.ErrNotFound) {
		t.Errorf("worker-1 is still in Velrod: %v", err)
	}
	// The control plane's fix stays, with the cluster's checks
	if left, err := store.AppliedFixes(ctx, c.ID); err != nil || len(left) != 1 || left[0].NodeID != cp.ID {
		t.Errorf("fixes left = %+v, %v; want the control plane's", left, err)
	}
	if _, err := store.Latest(ctx, c.ID); err != nil {
		t.Errorf("the cluster's checks went: %v", err)
	}
}
