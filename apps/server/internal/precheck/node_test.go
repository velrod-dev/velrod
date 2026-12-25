package precheck

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

// setUp records a done setup of the whole cluster, with every node it has now through all of its stages.
func setUp(t *testing.T, pool *pgxpool.Pool, c clusters.Cluster) {
	t.Helper()
	ctx := t.Context()
	var run uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO setup_runs (cluster_id, status) VALUES ($1, 'done') RETURNING id`, c.ID).Scan(&run); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO setup_stages (run_id, node_id, stage, position, status)
		SELECT $1, id, 'packages', 0, 'done' FROM nodes WHERE cluster_id = $2`, run, c.ID); err != nil {
		t.Fatal(err)
	}
}

// joining adds a worker to the cluster, which joins it on its own once it's set up.
func joining(t *testing.T, pool *pgxpool.Pool, c clusters.Cluster, name string) uuid.UUID {
	t.Helper()
	n, err := nodes.NewStore(pool).AddWorker(t.Context(), nodes.New{ClusterID: c.ID, Name: name, Address: name + ".example.com", SSHPort: 22, SSHUser: "root"})
	if err != nil {
		t.Fatal(err)
	}
	return n.ID
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestStartNodeChecksAWorkerJoiningASetUpCluster(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	c := createCluster(t, pool, "prod")
	cp := c.Nodes[0].ID
	exec := func(query string, args ...any) {
		t.Helper()
		time.Sleep(2 * time.Millisecond)
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}

	// Before setup, the cluster's own checks cover every node
	early := joining(t, pool, c, "w2")
	if _, err := store.StartNode(ctx, early); !errors.Is(err, ErrNotSetUp) {
		t.Errorf("before setup: err = %v, want ErrNotSetUp", err)
	}
	setUp(t, pool, c)
	if _, err := store.StartNode(ctx, cp); !errors.Is(err, ErrNodeSetUp) {
		t.Errorf("a node the setup went through: err = %v, want ErrNodeSetUp", err)
	}
	if _, err := store.StartNode(ctx, uuid.New()); !errors.Is(err, ErrNodeNotFound) {
		t.Errorf("unknown node: err = %v, want ErrNodeNotFound", err)
	}

	// Workers that join are checked on their own, side by side, one run each
	w3, w4 := joining(t, pool, c, "w3"), joining(t, pool, c, "w4")
	first, err := store.StartNode(ctx, w3)
	if err != nil || first.NodeID == nil || *first.NodeID != w3 || first.ClusterID != c.ID {
		t.Fatalf("StartNode(w3) = %+v, %v; want a run of w3", first, err)
	}
	if _, err := store.StartNode(ctx, w4); err != nil {
		t.Errorf("w4 beside w3: %v", err)
	}
	if _, err := store.StartNode(ctx, w3); !errors.Is(err, scope.ErrChecking) {
		t.Errorf("w3 again: err = %v, want scope.ErrChecking", err)
	}
	if _, err := store.Start(ctx, c.ID); !errors.Is(err, ErrSetUp) {
		t.Errorf("the whole cluster once set up: err = %v, want ErrSetUp", err)
	}
	exec(`UPDATE precheck_runs SET status = 'done' WHERE cluster_id = $1`, c.ID)

	// Another node's rollback goes on beside them; the node's own, or the whole cluster's, holds it back
	exec(`INSERT INTO rollbacks (cluster_id, node_id, step) VALUES ($1, $2, 'checks')`, c.ID, w4)
	if _, err := store.StartNode(ctx, w4); !errors.Is(err, scope.ErrRollingBack) {
		t.Errorf("w4 while it's rolled back: err = %v, want scope.ErrRollingBack", err)
	}
	if _, err := store.StartNode(ctx, w3); err != nil {
		t.Errorf("w3 while w4 is rolled back: %v", err)
	}
	exec(`UPDATE precheck_runs SET status = 'done' WHERE cluster_id = $1`, c.ID)
	exec(`UPDATE rollbacks SET status = 'done' WHERE cluster_id = $1`, c.ID)
	// So does each of the cluster's other runs: an upgrade and a renewal restart the API server its check must reach
	for kind, want := range map[string]error{"upgrade": scope.ErrUpgrading, "gateway": scope.ErrChangingGateway, "certificates": scope.ErrRenewing} {
		exec(`INSERT INTO setup_runs (cluster_id, kind, status, from_release, to_release, mode) SELECT $1, k, 'running', CASE k WHEN 'upgrade' THEN '1.37.3' END,
			CASE k WHEN 'upgrade' THEN '1.37.4' END, CASE k WHEN 'upgrade' THEN 'one-at-a-time' END FROM (SELECT $2::text) t (k)`, c.ID, kind)
		if _, err := store.StartNode(ctx, w3); !errors.Is(err, want) {
			t.Errorf("w3 during a run of the kind %s: err = %v, want %v", kind, err, want)
		}
		exec(`DELETE FROM setup_runs WHERE cluster_id = $1 AND kind = $2`, c.ID, kind)
		exec(`UPDATE precheck_runs SET status = 'done' WHERE cluster_id = $1`, c.ID)
	}
	exec(`INSERT INTO rollbacks (cluster_id, step) VALUES ($1, 'setup')`, c.ID)
	if _, err := store.StartNode(ctx, w3); !errors.Is(err, scope.ErrRollingBack) {
		t.Errorf("w3 while the cluster is rolled back: err = %v, want scope.ErrRollingBack", err)
	}

	// Each node's latest is its own; the cluster's latest leaves them out
	if latest, err := store.LatestNode(ctx, w3); err != nil || latest.NodeID == nil || *latest.NodeID != w3 || latest.ID == first.ID {
		t.Errorf("LatestNode(w3) = %+v, %v; want w3's newer run", latest, err)
	}
	if _, err := store.LatestNode(ctx, cp); !errors.Is(err, ErrNoRun) {
		t.Errorf("LatestNode of a node checked with its cluster: err = %v, want ErrNoRun", err)
	}
	if _, err := store.LatestNode(ctx, uuid.New()); !errors.Is(err, ErrNodeNotFound) {
		t.Errorf("LatestNode of an unknown node: err = %v, want ErrNodeNotFound", err)
	}
	if _, err := store.Latest(ctx, c.ID); !errors.Is(err, ErrNoRun) {
		t.Errorf("the cluster's latest: err = %v, want ErrNoRun, as only nodes were checked", err)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestConnectedClusterChecksOnlyTheWorkersAddedToIt(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	c := createCluster(t, pool, "prod")
	if _, err := pool.Exec(ctx, `UPDATE nodes SET connected = true WHERE cluster_id = $1`, c.ID); err != nil {
		t.Fatal(err)
	}

	// Set up by someone else, the checks would take what runs there for problems
	if _, err := store.Start(ctx, c.ID); !errors.Is(err, scope.ErrConnected) {
		t.Errorf("the whole cluster: err = %v, want scope.ErrConnected", err)
	}
	for _, n := range c.Nodes {
		if _, err := store.StartNode(ctx, n.ID); !errors.Is(err, scope.ErrConnected) {
			t.Errorf("%s, which it came with: err = %v, want scope.ErrConnected", n.Name, err)
		}
	}
	w2 := joining(t, pool, c, "w2")
	if run, err := store.StartNode(ctx, w2); err != nil || run.NodeID == nil || *run.NodeID != w2 {
		t.Errorf("a worker added to it: StartNode = %+v, %v; want a run of w2", run, err)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestNodeFixesCheckTheirNodeAgain(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	c := createCluster(t, pool, "prod")
	setUp(t, pool, c)
	w2, w3 := joining(t, pool, c, "w2"), joining(t, pool, c, "w3")

	run, err := store.StartNode(ctx, w2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE precheck_runs SET status = 'done' WHERE id = $1`, run.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO precheck_results (run_id, node_id, position, check_id, title, status, message, fix)
		VALUES ($1, $2, 0, 'swap', 'Swap', 'failed', 'On.', '{"summary": "Turns it off.", "commands": ["swapoff -a"], "restart": false}')`, run.ID, w2); err != nil {
		t.Fatal(err)
	}
	// w3 being checked doesn't hold back w2's fixes, which check w2 again on its own
	if _, err := store.StartNode(ctx, w3); err != nil {
		t.Fatal(err)
	}
	fixing, err := store.StartFixes(ctx, run.ID, []FixPick{{NodeID: w2, Check: "swap"}})
	if err != nil {
		t.Fatalf("StartFixes: %v", err)
	}
	if fixing.NodeID == nil || *fixing.NodeID != w2 || len(fixing.Fixes) != 1 || fixing.Fixes[0].NodeID != w2 {
		t.Errorf("fixing run = %+v, want one of w2 with its fix", fixing)
	}
	if _, err := store.StartFixes(ctx, run.ID, []FixPick{{NodeID: w2, Check: "swap"}}); !errors.Is(err, scope.ErrChecking) {
		t.Errorf("fixing again while that runs: err = %v, want scope.ErrChecking", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE precheck_runs SET status = 'done' WHERE id = $1`, fixing.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.StartFixes(ctx, run.ID, []FixPick{{NodeID: w2, Check: "swap"}}); !errors.Is(err, ErrStale) {
		t.Errorf("fixing from a run w2 has been checked again since: err = %v, want ErrStale", err)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestWorkerChecksAJoiningNodeAlone(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	c := createCluster(t, pool, "prod")
	setUp(t, pool, c)
	w2 := joining(t, pool, c, "w2")
	signer := newSigner(t)
	presented := newSigner(t).PublicKey()

	w := NewWorker(NewStore(pool, nil), clusters.NewStore(pool), signerFunc(func() (ssh.Signer, error) { return signer, nil }))
	w.check = func(context.Context, ssh.Signer, clusters.Cluster, map[uuid.UUID]ssh.PublicKey, Logger) []NodeReport {
		t.Error("a run of one node checked the whole cluster")
		return nil
	}
	var asked []uuid.UUID
	w.checkJoining = func(_ context.Context, _ ssh.Signer, got clusters.Cluster, nodeID uuid.UUID, _ map[uuid.UUID]ssh.PublicKey, log Logger) []NodeReport {
		asked = append(asked, nodeID)
		if len(got.Nodes) != 3 {
			t.Errorf("checking w2 with %d nodes of its cluster, want all 3 to compare it with", len(got.Nodes))
		}
		log(nodeID, LevelInfo, "Connecting.")
		return []NodeReport{{NodeID: nodeID, HostKey: presented, Results: []Result{{Check: "login", Title: "SSH login", Status: Passed, Message: "Logged in."}}}}
	}
	next := work(t, pool, w)

	run, err := store.StartNode(ctx, w2)
	if err != nil {
		t.Fatal(err)
	}
	if kind := next(); kind != river.EventKindJobCompleted {
		t.Fatalf("job ended as %s, want completed", kind)
	}
	if len(asked) != 1 || asked[0] != w2 {
		t.Errorf("checked %v, want w2 alone", asked)
	}
	latest, err := store.LatestNode(ctx, w2)
	if err != nil {
		t.Fatal(err)
	}
	if latest.ID != run.ID || latest.Status != RunDone || len(latest.Nodes) != 1 || latest.Nodes[0].NodeID != w2 {
		t.Errorf("latest = %+v, want the run done with w2's results alone", latest)
	}
	keys, err := nodes.HostKeys(ctx, pool, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !sameKey(keys[w2], presented) {
		t.Errorf("w2's recorded host key = %v, want the one it presented", keys[w2])
	}
	got, err := nodes.NewStore(pool).InCluster(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range got {
		if want := map[bool]nodes.Status{true: nodes.StatusChecked, false: nodes.StatusSetUp}[n.ID == w2]; n.Status != want {
			t.Errorf("%s is %s, want %s", n.Name, n.Status, want)
		}
	}
}
