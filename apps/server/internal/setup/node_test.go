package setup

import (
	"context"
	"errors"
	"slices"
	"strings"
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
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

// setUpCluster records a done setup of the whole cluster, with every node it has now through all of its stages.
func setUpCluster(t *testing.T, pool *pgxpool.Pool, c clusters.Cluster) {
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

// joiningNode adds a worker to the cluster, which joins it on its own once it's set up.
func joiningNode(t *testing.T, pool *pgxpool.Pool, c clusters.Cluster, name string) nodes.Node {
	t.Helper()
	n, err := nodes.NewStore(pool).AddWorker(t.Context(), nodes.New{ClusterID: c.ID, Name: name, Address: name + ".example.com", SSHPort: 22, SSHUser: "root"})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// nodeChecked records a check of the node on its own with the status given, and one result if any.
func nodeChecked(t *testing.T, pool *pgxpool.Pool, c clusters.Cluster, nodeID uuid.UUID, status, result string) {
	t.Helper()
	time.Sleep(2 * time.Millisecond)
	var run uuid.UUID
	if err := pool.QueryRow(t.Context(), `INSERT INTO precheck_runs (cluster_id, node_id, status) VALUES ($1, $2, $3) RETURNING id`,
		c.ID, nodeID, status).Scan(&run); err != nil {
		t.Fatal(err)
	}
	if result != "" {
		if _, err := pool.Exec(t.Context(), `INSERT INTO precheck_results (run_id, node_id, position, check_id, title, status, message)
			VALUES ($1, $2, 0, 'memory', 'Memory', $3, 'Found.')`, run, nodeID, result); err != nil {
			t.Fatal(err)
		}
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestStartNodeSetsUpAWorkerJoiningOnItsOwn(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	c := createCluster(t, pool, "prod", 1)
	cp := c.Nodes[0]
	exec := func(sql string, args ...any) {
		t.Helper()
		time.Sleep(2 * time.Millisecond)
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(nodeID uuid.UUID, want error, when string) {
		t.Helper()
		if _, err := store.StartNode(ctx, nodeID); !errors.Is(err, want) {
			t.Errorf("%s: err = %v, want %v", when, err, want)
		}
	}

	// A worker added before setup is set up with its cluster
	early := joiningNode(t, pool, c, "w2")
	nodeChecked(t, pool, c, early.ID, "done", "passed")
	expect(early.ID, ErrClusterNotSetUp, "before the cluster is set up")
	setUpCluster(t, pool, c)
	expect(early.ID, ErrNodeSetUp, "a worker the cluster's setup covered")
	expect(cp.ID, ErrNodeSetUp, "the control plane")
	expect(uuid.New(), ErrNodeNotFound, "an unknown node")

	// Its own checks must have finished, found nothing failing, and not been rolled back since
	w3 := joiningNode(t, pool, c, "w3")
	expect(w3.ID, ErrNotChecked, "never checked")
	nodeChecked(t, pool, c, w3.ID, "running", "")
	expect(w3.ID, ErrChecking, "while it's checked")
	exec(`UPDATE precheck_runs SET status = 'done' WHERE node_id = $1`, w3.ID)
	nodeChecked(t, pool, c, w3.ID, "done", "failed")
	expect(w3.ID, ErrChecksFailed, "its checks found a failure")
	nodeChecked(t, pool, c, w3.ID, "done", "passed")
	exec(`INSERT INTO rollbacks (cluster_id, node_id, step, status) VALUES ($1, $2, 'checks', 'failed')`, c.ID, w3.ID)
	expect(w3.ID, ErrNotChecked, "its checks were rolled back part way since")
	nodeChecked(t, pool, c, w3.ID, "done", "passed")
	w4 := joiningNode(t, pool, c, "w4")
	nodeChecked(t, pool, c, w4.ID, "done", "passed")

	// The whole cluster's rollback holds it back; then workers set up side by side, one run each
	exec(`INSERT INTO rollbacks (cluster_id, step) VALUES ($1, 'checks')`, c.ID)
	expect(w3.ID, ErrRollingBack, "while the cluster is rolled back")
	exec(`UPDATE rollbacks SET status = 'done' WHERE node_id IS NULL`)
	run, err := store.StartNode(ctx, w3.ID)
	if err != nil || run.NodeID == nil || *run.NodeID != w3.ID || run.Status != RunQueued {
		t.Fatalf("StartNode(w3) = %+v, %v", run, err)
	}
	if len(run.Nodes) != 1 || run.Nodes[0].NodeID != w3.ID || len(run.Nodes[0].Stages) != 2 ||
		run.Nodes[0].Stages[0].ID != StagePackages || run.Nodes[0].Stages[1].ID != StageJoin {
		t.Errorf("the run's stages = %+v, want w3's packages then join", run.Nodes)
	}
	if _, err := store.StartNode(ctx, w4.ID); err != nil {
		t.Errorf("w4 beside w3: %v", err)
	}
	expect(w3.ID, ErrRunning, "w3 again")

	// Each node's latest is its own; the cluster's leaves them out
	if latest, err := store.LatestNode(ctx, w3.ID); err != nil || latest.ID != run.ID {
		t.Errorf("LatestNode(w3) = %+v, %v", latest, err)
	}
	if _, err := store.LatestNode(ctx, cp.ID); !errors.Is(err, ErrNoRun) {
		t.Errorf("LatestNode of a node set up with its cluster: err = %v, want ErrNoRun", err)
	}
	if _, err := store.LatestNode(ctx, uuid.New()); !errors.Is(err, ErrNodeNotFound) {
		t.Errorf("LatestNode of an unknown node: err = %v, want ErrNodeNotFound", err)
	}
	if latest, err := store.Latest(ctx, c.ID); err != nil || latest.NodeID != nil {
		t.Errorf("the cluster's latest = %+v, %v; want its own", latest, err)
	}
	got, err := nodes.NewStore(pool).InCluster(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range got {
		want := map[string]nodes.Status{"cp-1": nodes.StatusSetUp, "worker-1": nodes.StatusSetUp, "w2": nodes.StatusSetUp, "w3": nodes.StatusSettingUp,
			"w4": nodes.StatusSettingUp}[n.Name]
		if n.Status != want {
			t.Errorf("%s is %s, want %s", n.Name, n.Status, want)
		}
	}

	// A failed setup is picked up where it stopped; once one is done, the node is set up
	exec(`UPDATE setup_stages SET status = 'done' WHERE run_id = $1 AND stage = 'packages'`, run.ID)
	exec(`UPDATE setup_stages SET status = 'failed', error = 'kubeadm join failed.' WHERE run_id = $1 AND stage = 'join'`, run.ID)
	exec(`UPDATE setup_runs SET status = 'failed' WHERE id = $1`, run.ID)
	again, err := store.StartNode(ctx, w3.ID)
	if err != nil || again.ID == run.ID {
		t.Fatalf("StartNode after a failure = %+v, %v", again, err)
	}
	if st := again.Nodes[0].Stages; st[0].Status != StageDone || st[1].Status != StagePending || st[1].Error != "" {
		t.Errorf("stages after a failure = %+v, want packages done and join waiting", st)
	}
	if _, err := store.Status(ctx, run.ID); !errors.Is(err, ErrRunNotFound) {
		t.Errorf("the failed run is left: %v", err)
	}
	exec(`UPDATE setup_stages SET status = 'done' WHERE run_id = $1`, again.ID)
	exec(`UPDATE setup_runs SET status = 'done' WHERE id = $1`, again.ID)
	expect(w3.ID, ErrNodeSetUp, "once its setup is done")
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestWorkerSetsUpAJoiningNodeAtTheAPIServersRelease(t *testing.T) {
	quickNetwork(t, time.Minute)
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	c := createCluster(t, pool, "prod", 1)
	setUpCluster(t, pool, c)
	w2 := joiningNode(t, pool, c, "w2")
	nodeChecked(t, pool, c, w2.ID, "done", "passed")
	key := newSigner(t).PublicKey()
	for _, id := range []uuid.UUID{c.Nodes[0].ID, c.Nodes[1].ID, w2.ID} {
		if err := nodes.RecordHostKey(ctx, pool, id, key); err != nil {
			t.Fatal(err)
		}
	}

	// The control plane runs 1.37.2, though the repository's latest is 1.37.3
	cpMachine := newFakeNode()
	withControlPlane(t, cpMachine)
	cpMachine.applied, cpMachine.clusterNodes = "the Pod network", 3
	cpMachine.installed["kubeadm"] = "1.37.2-1.1"
	machines := map[string]*fakeNode{c.Nodes[0].Address: cpMachine, w2.Address: newFakeNode()}
	signer := newSigner(t)
	w := NewWorker(NewStore(pool, nil), clusters.NewStore(pool), signerFunc(func() (ssh.Signer, error) { return signer, nil }))
	w.dial = func(_ context.Context, target remote.Target, _ ssh.Signer, _ ssh.PublicKey) (session, error) {
		m, ok := machines[target.Address]
		if !ok {
			t.Errorf("logged in to %s, which this run doesn't set up", target.Address)
			return nil, errors.New("no such node")
		}
		return m, nil
	}
	next := work(t, pool, func(workers *river.Workers) { river.AddWorker(workers, w) })

	run, err := store.StartNode(ctx, w2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if kind := next(); kind != river.EventKindJobCompleted {
		t.Fatalf("job ended as %s", kind)
	}
	latest, err := store.LatestNode(ctx, w2.ID)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := store.Logs(ctx, run.ID, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var log []string
	for _, l := range lines {
		log = append(log, string(l.Level)+" "+l.Message)
	}
	if latest.Status != RunDone || latest.Nodes[0].Stages[0].Status != StageDone || latest.Nodes[0].Stages[1].Status != StageDone {
		t.Fatalf("run = %+v\n%s", latest, strings.Join(log, "\n"))
	}
	m := machines[w2.Address]
	for _, name := range kubernetesPackages {
		if m.installed[name] != "1.37.2-1.1" {
			t.Errorf("%s is %s on w2, want the API server's 1.37.2-1.1", name, m.installed[name])
		}
	}
	if !strings.Contains(m.joinConfig, `name: "w2"`) || len(cpMachine.tokens) != 0 {
		t.Errorf("join config:\n%s\ntokens left on the control plane: %q", m.joinConfig, cpMachine.tokens)
	}
	for _, line := range []string{
		"info The API server runs Kubernetes 1.37.2, so the node gets exactly that: the kubelet must not be newer than the API server.",
		"info Installing kubelet, kubeadm and kubectl 1.37.2, and crictl.",
		"success Finished: w2 has joined prod.",
	} {
		if !slices.Contains(log, line) {
			t.Errorf("log lacks %q:\n%s", line, strings.Join(log, "\n"))
		}
	}
	// CoreDNS spreads over the nodes the API server has
	if !slices.ContainsFunc(cpMachine.changed, func(c string) bool { return strings.Contains(c, " delete pod ") }) {
		t.Errorf("CoreDNS wasn't rebalanced: %q", cpMachine.changed)
	}
	if n, err := nodes.NewStore(pool).InCluster(ctx, c.ID); err != nil || n[2].Name != "w2" || n[2].Status != nodes.StatusSetUp {
		t.Errorf("nodes = %+v, %v", n, err)
	}
}
