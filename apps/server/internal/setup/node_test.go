package setup

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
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
	"github.com/velrod-dev/velrod/apps/server/internal/precheck"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/rollback"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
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
	expect(w3.ID, scope.ErrChecking, "while it's checked")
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
	expect(w3.ID, scope.ErrRollingBack, "while the cluster is rolled back")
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
	expect(w3.ID, scope.ErrSettingUp, "w3 again")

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
func TestConnectedClusterSetsUpOnlyTheWorkersAddedToIt(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	c := createCluster(t, pool, "prod", 1)
	if _, err := pool.Exec(ctx, `UPDATE nodes SET connected = true WHERE cluster_id = $1`, c.ID); err != nil {
		t.Fatal(err)
	}

	// Even with every node checked, setting up what someone else set up would reset its control plane
	checked(t, pool, c, "done", "passed", c.Nodes[0].ID, c.Nodes[1].ID)
	if _, err := store.Start(ctx, c.ID); !errors.Is(err, ErrSetUp) {
		t.Errorf("the whole cluster: err = %v, want ErrSetUp", err)
	}
	for _, n := range c.Nodes {
		nodeChecked(t, pool, c, n.ID, "done", "passed")
		if _, err := store.StartNode(ctx, n.ID); !errors.Is(err, ErrNodeSetUp) {
			t.Errorf("%s, which it came with: err = %v, want ErrNodeSetUp", n.Name, err)
		}
	}
	w2 := joiningNode(t, pool, c, "w2")
	nodeChecked(t, pool, c, w2.ID, "done", "passed")
	if run, err := store.StartNode(ctx, w2.ID); err != nil || run.NodeID == nil || *run.NodeID != w2.ID {
		t.Errorf("a worker added to it: StartNode = %+v, %v; want a run of w2", run, err)
	}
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

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestStartNodeRollbackOfASetup(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	c := createCluster(t, pool, "prod", 1)
	setUpCluster(t, pool, c)
	w2, w3 := joiningNode(t, pool, c, "w2"), joiningNode(t, pool, c, "w3")
	exec := func(sql string, args ...any) {
		t.Helper()
		time.Sleep(2 * time.Millisecond)
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(nodeID uuid.UUID, want error, when string) {
		t.Helper()
		if _, err := store.StartNodeRollback(ctx, nodeID); !errors.Is(err, want) {
			t.Errorf("%s: err = %v, want %v", when, err, want)
		}
	}
	expect(uuid.New(), ErrNodeNotFound, "an unknown node")
	expect(w2.ID, ErrNoRun, "a node with no setup of its own")
	expect(c.Nodes[0].ID, ErrNoRun, "a node set up with its cluster")

	exec(`INSERT INTO setup_runs (cluster_id, node_id, status) VALUES ($1, $2, 'running')`, c.ID, w2.ID)
	expect(w2.ID, scope.ErrSettingUp, "while it's set up")
	exec(`UPDATE setup_runs SET status = 'failed' WHERE node_id = $1`, w2.ID)
	exec(`INSERT INTO precheck_runs (cluster_id, node_id, status) VALUES ($1, $2, 'running')`, c.ID, w2.ID)
	expect(w2.ID, scope.ErrChecking, "while it's checked")
	exec(`UPDATE precheck_runs SET status = 'done'`)
	exec(`INSERT INTO rollbacks (cluster_id, step) VALUES ($1, 'checks')`, c.ID)
	expect(w2.ID, scope.ErrRollingBack, "while the whole cluster is rolled back")
	exec(`UPDATE rollbacks SET status = 'done'`)

	// A failed setup is rolled back too; nodes roll back side by side, each once at a time
	exec(`INSERT INTO setup_runs (cluster_id, node_id, status) VALUES ($1, $2, 'done')`, c.ID, w3.ID)
	r, err := store.StartNodeRollback(ctx, w2.ID)
	if err != nil || r.NodeID == nil || *r.NodeID != w2.ID || r.Step != rollback.StepSetup {
		t.Fatalf("StartNodeRollback(w2) = %+v, %v", r, err)
	}
	if _, err := store.StartNodeRollback(ctx, w3.ID); err != nil {
		t.Errorf("w3 beside w2: %v", err)
	}
	expect(w2.ID, scope.ErrRollingBack, "w2 again")
	if _, err := store.StartRollback(ctx, c.ID); !errors.Is(err, scope.ErrRollingBack) {
		t.Errorf("the whole cluster's while nodes roll back: err = %v, want scope.ErrRollingBack", err)
	}
}

// recording runs commands on a fake node, noting each in a list every node shares, in the order they come.
type recording struct {
	*fakeNode
	name string
	mu   *sync.Mutex
	ran  *[]string
}

func (r recording) Run(ctx context.Context, cmd string, stdin io.Reader) (remote.Output, error) {
	r.mu.Lock()
	*r.ran = append(*r.ran, r.name+": "+cmd)
	r.mu.Unlock()
	return r.fakeNode.Run(ctx, cmd, stdin)
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestWorkerRollsAJoinedNodeBack(t *testing.T) {
	quickNetwork(t, time.Minute)
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store, rollbacks := NewStore(pool, inserter), rollback.NewStore(pool)
	c := createCluster(t, pool, "prod", 1)
	setUpCluster(t, pool, c)
	cp, w2 := c.Nodes[0], joiningNode(t, pool, c, "w2")
	nodeChecked(t, pool, c, w2.ID, "done", "passed")
	key := newSigner(t).PublicKey()
	for _, id := range []uuid.UUID{cp.ID, c.Nodes[1].ID, w2.ID} {
		if err := nodes.RecordHostKey(ctx, pool, id, key); err != nil {
			t.Fatal(err)
		}
	}
	cpMachine, w2Machine := newFakeNode(), newFakeNode()
	withControlPlane(t, cpMachine)
	cpMachine.applied, cpMachine.clusterNodes = "the Pod network", 3
	var mu sync.Mutex
	var ran []string
	machines := map[string]session{cp.Address: recording{cpMachine, "cp-1", &mu, &ran}, w2.Address: recording{w2Machine, "w2", &mu, &ran}}
	dial := func(_ context.Context, target remote.Target, _ ssh.Signer, _ ssh.PublicKey) (session, error) {
		if m, ok := machines[target.Address]; ok {
			return m, nil
		}
		t.Errorf("logged in to %s, which this rollback leaves alone", target.Address)
		return nil, errors.New("no such node")
	}
	signer := newSigner(t)
	w := NewWorker(NewStore(pool, nil), clusters.NewStore(pool), signerFunc(func() (ssh.Signer, error) { return signer, nil }))
	rw := NewRollbackWorker(NewStore(pool, nil), clusters.NewStore(pool), signerFunc(func() (ssh.Signer, error) { return signer, nil }))
	w.dial, rw.dial = dial, dial
	next := work(t, pool, func(workers *river.Workers) {
		river.AddWorker(workers, w)
		river.AddWorker(workers, rw)
	})
	if _, err := store.StartNode(ctx, w2.ID); err != nil {
		t.Fatal(err)
	}
	if kind := next(); kind != river.EventKindJobCompleted {
		t.Fatalf("setup ended as %s", kind)
	}
	cpMachine.k8sNodes = map[string]*fakeNode{"cp-1": cpMachine, "worker-1": newFakeNode(), "w2": w2Machine}
	status := func() nodes.Status {
		t.Helper()
		list, err := nodes.NewStore(pool).InCluster(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		return list[2].Status
	}

	// A Pod that won't leave stops it before anything changes on the node
	drain := kubectl + " drain 'w2' --ignore-daemonsets --delete-emptydir-data --force --timeout=5m0s"
	cpMachine.fail = map[string]string{drain: "error: cannot evict pod as it would violate the pod's disruption budget."}
	if _, err := store.StartNodeRollback(ctx, w2.ID); err != nil {
		t.Fatal(err)
	}
	if kind := next(); kind != river.EventKindJobCompleted {
		t.Fatalf("rollback ended as %s", kind)
	}
	r, err := rollbacks.LatestNode(ctx, w2.ID)
	if err != nil || r.Status != rollback.Failed || !strings.HasPrefix(r.Error, "Velrod couldn't drain w2") {
		t.Fatalf("the rollback = %+v, %v", r, err)
	}
	if w2Machine.installed["kubelet"] == "" || cpMachine.k8sNodes["w2"] == nil || status() != nodes.StatusRollbackFailed {
		t.Errorf("after a failed drain: kubelet %q, Nodes %q, status %s", w2Machine.installed["kubelet"], cpMachine.nodeNames(), status())
	}

	// Once it can, it drains the node, undoes setup with kubeadm reset first, then deletes the Node
	cpMachine.fail = nil
	ran = nil
	if _, err := store.StartNodeRollback(ctx, w2.ID); err != nil {
		t.Fatal(err)
	}
	if kind := next(); kind != river.EventKindJobCompleted {
		t.Fatalf("rollback ended as %s", kind)
	}
	r, err = rollbacks.LatestNode(ctx, w2.ID)
	if err != nil || r.Status != rollback.Done {
		t.Fatalf("the rollback = %+v, %v", r, err)
	}
	at := func(machine, command string) int {
		return slices.IndexFunc(ran, func(cmd string) bool { return strings.HasPrefix(cmd, machine+": ") && strings.Contains(cmd, command) })
	}
	drained, reset, deleted := at("cp-1", " drain "), at("w2", "kubeadm reset --force"), at("cp-1", " delete node ")
	if drained == -1 || reset == -1 || deleted == -1 || drained > reset || reset > deleted {
		t.Errorf("drain at %d, reset at %d, delete at %d; want them in that order:\n%s", drained, reset, deleted, strings.Join(ran, "\n"))
	}
	if w2Machine.installed["kubelet"] != "" || cpMachine.k8sNodes["w2"] != nil {
		t.Errorf("after the rollback: kubelet %q, Nodes %q", w2Machine.installed["kubelet"], cpMachine.nodeNames())
	}
	if _, err := store.LatestNode(ctx, w2.ID); !errors.Is(err, ErrNoRun) {
		t.Errorf("its setup is left: %v", err)
	}
	if latest, err := store.Latest(ctx, c.ID); err != nil || latest.Status != RunDone {
		t.Errorf("the cluster's own setup = %+v, %v; want it left done", latest, err)
	}
	// Its checks stand, so it's checked, ready to set up again
	if got := status(); got != nodes.StatusChecked {
		t.Errorf("w2 is %s, want checked", got)
	}
	lines, err := rollbacks.Logs(ctx, r.ID, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if last := lines[len(lines)-1].Message; last != "Finished: w2 is as it was before setup, and no longer in prod." {
		t.Errorf("the log ends with %q", last)
	}
}

// onCommand runs do once, before the first command of its session that contains match.
type onCommand struct {
	session
	match string
	do    func()
}

func (o *onCommand) Run(ctx context.Context, cmd string, stdin io.Reader) (remote.Output, error) {
	if o.do != nil && strings.Contains(cmd, o.match) {
		do := o.do
		o.do = nil
		do()
	}
	return o.session.Run(ctx, cmd, stdin)
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestRollingANodeBackLeavesAnotherServersNode(t *testing.T) {
	quickNetwork(t, time.Minute)
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store, rollbacks := NewStore(pool, inserter), rollback.NewStore(pool)
	c := createCluster(t, pool, "prod", 1)
	setUpCluster(t, pool, c)
	cp, w2 := c.Nodes[0], joiningNode(t, pool, c, "w2")
	nodeChecked(t, pool, c, w2.ID, "done", "passed")
	key := newSigner(t).PublicKey()
	for _, id := range []uuid.UUID{cp.ID, c.Nodes[1].ID, w2.ID} {
		if err := nodes.RecordHostKey(ctx, pool, id, key); err != nil {
			t.Fatal(err)
		}
	}
	// other is another server, which takes the name w2 in the cluster
	cpMachine, w2Machine, other := newFakeNode(), newFakeNode(), newFakeNode()
	withControlPlane(t, cpMachine)
	cpMachine.applied, cpMachine.clusterNodes = "the Pod network", 3
	var mu sync.Mutex
	var ran []string
	w2Session := &onCommand{session: recording{w2Machine, "w2", &mu, &ran}}
	machines := map[string]session{cp.Address: recording{cpMachine, "cp-1", &mu, &ran}, w2.Address: w2Session}
	dial := func(_ context.Context, target remote.Target, _ ssh.Signer, _ ssh.PublicKey) (session, error) {
		if m, ok := machines[target.Address]; ok {
			return m, nil
		}
		t.Errorf("logged in to %s, which this rollback leaves alone", target.Address)
		return nil, errors.New("no such node")
	}
	signer := newSigner(t)
	w := NewWorker(NewStore(pool, nil), clusters.NewStore(pool), signerFunc(func() (ssh.Signer, error) { return signer, nil }))
	rw := NewRollbackWorker(NewStore(pool, nil), clusters.NewStore(pool), signerFunc(func() (ssh.Signer, error) { return signer, nil }))
	w.dial, rw.dial = dial, dial
	next := work(t, pool, func(workers *river.Workers) {
		river.AddWorker(workers, w)
		river.AddWorker(workers, rw)
	})

	setUp := func(t *testing.T, want RunStatus) {
		t.Helper()
		if _, err := store.StartNode(ctx, w2.ID); err != nil {
			t.Fatal(err)
		}
		if kind := next(); kind != river.EventKindJobCompleted {
			t.Fatalf("setup ended as %s", kind)
		}
		if run, err := store.LatestNode(ctx, w2.ID); err != nil || run.Status != want {
			t.Fatalf("setup = %+v, %v; want %s", run, err, want)
		}
	}
	// joined is the server the join recorded, if it did
	joined := func(t *testing.T) identity {
		t.Helper()
		var changes []Change
		if err := pool.QueryRow(ctx, `SELECT changes FROM setup_stages WHERE node_id = $1 AND stage = 'join'`, w2.ID).Scan(&changes); err != nil {
			t.Fatal(err)
		}
		id, _ := joinedAs([]recorded{{change: changes[len(changes)-1]}})
		return id
	}
	// rollBack rolls w2's setup back, which must finish, and returns what its log says
	rollBack := func(t *testing.T) string {
		t.Helper()
		ran = nil
		if _, err := store.StartNodeRollback(ctx, w2.ID); err != nil {
			t.Fatal(err)
		}
		if kind := next(); kind != river.EventKindJobCompleted {
			t.Fatalf("rollback ended as %s", kind)
		}
		r, err := rollbacks.LatestNode(ctx, w2.ID)
		if err != nil || r.Status != rollback.Done {
			t.Fatalf("the rollback = %+v, %v", r, err)
		}
		lines, err := rollbacks.Logs(ctx, r.ID, 0, 1000)
		if err != nil {
			t.Fatal(err)
		}
		var log strings.Builder
		for _, l := range lines {
			log.WriteString(l.Message + "\n")
		}
		return log.String()
	}
	ranOn := func(machine, command string) bool {
		return slices.ContainsFunc(ran, func(cmd string) bool { return strings.HasPrefix(cmd, machine+": ") && strings.Contains(cmd, command) })
	}
	const readsServer = "cat /etc/machine-id"

	t.Run("the join records the server, and a Node another server runs under the name stays", func(t *testing.T) {
		setUp(t, RunDone)
		if got := joined(t); got != (identity{w2Machine.machineID, w2Machine.systemUUID}) {
			t.Fatalf("the join recorded %+v, want w2's %s and %s", got, w2Machine.machineID, w2Machine.systemUUID)
		}
		cpMachine.k8sNodes = map[string]*fakeNode{"cp-1": cpMachine, "w2": other}
		log := rollBack(t)
		if ranOn("cp-1", " drain ") || ranOn("cp-1", " delete node ") || cpMachine.k8sNodes["w2"] != other {
			t.Errorf("drained %v, deleted %v, Nodes %q; want the other server's Node left alone", ranOn("cp-1", " drain "), ranOn("cp-1", " delete node "), cpMachine.nodeNames())
		}
		if ranOn("w2", readsServer) || w2Machine.installed["kubelet"] != "" {
			t.Errorf("asked the server: %v; kubelet %q; want the record used, and setup undone on w2", ranOn("w2", readsServer), w2Machine.installed["kubelet"])
		}
		if !strings.Contains(log, "The Node named w2 runs on another server, by the machine ID and system UUID it reports. Velrod leaves it, and undoes setup on w2 alone.") {
			t.Errorf("the log doesn't say why it left the Node:\n%s", log)
		}
	})

	t.Run("without a record, the server says which it is", func(t *testing.T) {
		setUp(t, RunDone)
		// As a join from before Velrod kept one
		if _, err := pool.Exec(ctx, `UPDATE setup_stages SET changes = (SELECT jsonb_agg(ch - 'machineId' - 'systemUuid' ORDER BY i)
			FROM jsonb_array_elements(changes) WITH ORDINALITY AS e(ch, i)) WHERE node_id = $1`, w2.ID); err != nil {
			t.Fatal(err)
		}
		cpMachine.k8sNodes = map[string]*fakeNode{"cp-1": cpMachine, "w2": w2Machine}
		rollBack(t)
		if !ranOn("w2", readsServer) || !ranOn("cp-1", " drain ") || !ranOn("cp-1", " delete node ") || cpMachine.k8sNodes["w2"] != nil {
			t.Errorf("asked the server %v, drained %v, deleted %v, Nodes %q; want w2's own Node gone", ranOn("w2", readsServer),
				ranOn("cp-1", " drain "), ranOn("cp-1", " delete node "), cpMachine.nodeNames())
		}
	})

	t.Run("a join that failed recorded no server, and another's Node stays", func(t *testing.T) {
		w2Machine.fail = map[string]string{"kubeadm join --config /dev/stdin": "error execution phase preflight: couldn't validate the identity of the API Server\n"}
		setUp(t, RunFailed)
		w2Machine.fail = nil
		if got := joined(t); got != (identity{}) {
			t.Fatalf("the failed join recorded %+v", got)
		}
		cpMachine.k8sNodes = map[string]*fakeNode{"cp-1": cpMachine, "w2": other}
		rollBack(t)
		if !ranOn("w2", readsServer) || ranOn("cp-1", " drain ") || ranOn("cp-1", " delete node ") || cpMachine.k8sNodes["w2"] != other {
			t.Errorf("asked the server %v, drained %v, deleted %v, Nodes %q; want the other server's Node left alone", ranOn("w2", readsServer),
				ranOn("cp-1", " drain "), ranOn("cp-1", " delete node "), cpMachine.nodeNames())
		}
	})

	t.Run("a Node another server takes while w2 is reset stays", func(t *testing.T) {
		setUp(t, RunDone)
		cpMachine.k8sNodes = map[string]*fakeNode{"cp-1": cpMachine, "w2": w2Machine}
		w2Session.match, w2Session.do = "kubeadm reset", func() { cpMachine.k8sNodes["w2"] = other }
		log := rollBack(t)
		if !ranOn("cp-1", " drain ") || ranOn("cp-1", " delete node ") || cpMachine.k8sNodes["w2"] != other {
			t.Errorf("drained %v, deleted %v, Nodes %q; want w2 drained, and the Node another server took left", ranOn("cp-1", " drain "),
				ranOn("cp-1", " delete node "), cpMachine.nodeNames())
		}
		if !strings.Contains(log, "Another server took the name w2 while Velrod reset this one, so its Node stays.") {
			t.Errorf("the log doesn't say why it left the Node:\n%s", log)
		}
	})
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestRemovingAnOriginalWorker(t *testing.T) {
	quickNetwork(t, time.Minute)
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	c := createCluster(t, pool, "prod", 1)
	cp, w1 := c.Nodes[0], c.Nodes[1]
	key := newSigner(t).PublicKey()
	for _, n := range c.Nodes {
		if err := nodes.RecordHostKey(ctx, pool, n.ID, key); err != nil {
			t.Fatal(err)
		}
	}
	checked(t, pool, c, "done", "passed", cp.ID, w1.ID)
	cpMachine, w1Machine := newFakeNode(), newFakeNode()
	var mu sync.Mutex
	var ran []string
	machines := map[string]session{cp.Address: recording{cpMachine, "cp-1", &mu, &ran}, w1.Address: recording{w1Machine, "worker-1", &mu, &ran}}
	dial := func(_ context.Context, target remote.Target, _ ssh.Signer, _ ssh.PublicKey) (session, error) {
		return machines[target.Address], nil
	}
	signer := newSigner(t)
	keys := signerFunc(func() (ssh.Signer, error) { return signer, nil })
	w := NewWorker(NewStore(pool, nil), clusters.NewStore(pool), keys)
	rw := NewRollbackWorker(NewStore(pool, nil), clusters.NewStore(pool), keys)
	w.dial, rw.dial = dial, dial
	next := work(t, pool, func(workers *river.Workers) {
		river.AddWorker(workers, w)
		river.AddWorker(workers, rw)
		river.AddWorker(workers, precheck.NewRollbackWorker(precheck.NewStore(pool, nil), clusters.NewStore(pool), keys))
	})

	// The whole cluster set up, worker-1 joining it with its share of the cluster's setup
	if _, err := store.Start(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if kind := next(); kind != river.EventKindJobCompleted {
		t.Fatalf("setup ended as %s", kind)
	}
	if latest, err := store.Latest(ctx, c.ID); err != nil || latest.Status != RunDone {
		t.Fatalf("setup = %+v, %v", latest, err)
	}
	cpMachine.k8sNodes = map[string]*fakeNode{"cp-1": cpMachine, "worker-1": w1Machine}

	// Removing it rolls back its setup, then its checks, the last of which removes it, as deletion queues them
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r, err := rollback.Insert(ctx, tx, scope.Scope{Cluster: c.ID, Node: &w1.ID}, rollback.StepSetup, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inserter.InsertTx(ctx, tx, RollbackArgs{RollbackID: r.ID}, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for _, job := range []string{"setup rollback", "checks rollback"} {
		if kind := next(); kind != river.EventKindJobCompleted {
			t.Fatalf("%s ended as %s", job, kind)
		}
	}
	if _, err := nodes.NewStore(pool).Get(ctx, w1.ID); !errors.Is(err, nodes.ErrNotFound) {
		t.Errorf("worker-1 is still in Velrod: %v", err)
	}
	at := func(machine, command string) int {
		return slices.IndexFunc(ran, func(cmd string) bool { return strings.HasPrefix(cmd, machine+": ") && strings.Contains(cmd, command) })
	}
	// The name is quoted inside the quoted command
	drained, reset, deleted := at("cp-1", " drain '\\''worker-1'\\'' "), at("worker-1", "kubeadm reset --force"), at("cp-1", " delete node '\\''worker-1'\\'' ")
	if drained == -1 || reset == -1 || deleted == -1 || drained > reset || reset > deleted {
		t.Errorf("drain at %d, reset at %d, delete at %d; want them in that order", drained, reset, deleted)
	}
	// The control plane only drains it and deletes its Node; nothing of its own is undone
	if w1Machine.installed["kubelet"] != "" || cpMachine.k8sNodes["worker-1"] != nil || at("cp-1", "kubeadm reset") != -1 || cpMachine.installed["kubelet"] == "" {
		t.Errorf("after removing it: kubelet %q on worker-1, Nodes %q; the control plane reset: %v, its kubelet %q", w1Machine.installed["kubelet"],
			cpMachine.nodeNames(), at("cp-1", "kubeadm reset") != -1, cpMachine.installed["kubelet"])
	}
	// The cluster stays set up, on its control plane
	got, err := clusters.NewStore(pool).Get(ctx, c.ID)
	if err != nil || !got.SetUp || len(got.Nodes) != 1 || got.Nodes[0].Status != nodes.StatusSetUp {
		t.Errorf("the cluster = %+v, %v", got, err)
	}
	if latest, err := store.Latest(ctx, c.ID); err != nil || len(latest.Nodes) != 1 || latest.Nodes[0].NodeID != cp.ID {
		t.Errorf("the cluster's setup = %+v, %v; want the control plane's stages alone", latest, err)
	}
}
