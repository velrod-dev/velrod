package setup

import (
	"context"
	"crypto/ed25519"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/precheck"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

func createCluster(t *testing.T, pool *pgxpool.Pool, name string, workers int) clusters.Cluster {
	t.Helper()
	list := []nodes.New{{Role: nodes.RoleControlPlane, Name: "cp-1", Address: name + "-cp.example.com", SSHPort: 22, SSHUser: "root"}}
	for i := range workers {
		n := string(rune('1' + i))
		list = append(list, nodes.New{Role: nodes.RoleWorker, Name: "worker-" + n, Address: name + "-w" + n + ".example.com", SSHPort: 22, SSHUser: "ops"})
	}
	c, err := clusters.NewStore(pool).Create(t.Context(), clusters.New{
		Name: name, KubernetesVersion: "1.37", ContainerRuntime: clusters.RuntimeContainerd, CNI: clusters.CNIFlannel,
		PodNetworkCIDR: "10.244.0.0/16", ServiceCIDR: "10.96.0.0/12", DNSDomain: "cluster.local", Nodes: list,
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func newSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

type signerFunc func() (ssh.Signer, error)

func (f signerFunc) Signer(context.Context) (ssh.Signer, error) { return f() }

// checked records a check of the cluster with the status given, and a result for each node listed, failed or passed.
func checked(t *testing.T, pool *pgxpool.Pool, c clusters.Cluster, status string, result string, nodeIDs ...uuid.UUID) {
	t.Helper()
	var runID uuid.UUID
	// A moment apart, so each is the latest when it's recorded
	time.Sleep(2 * time.Millisecond)
	if err := pool.QueryRow(t.Context(), `INSERT INTO precheck_runs (cluster_id, status) VALUES ($1, $2) RETURNING id`, c.ID, status).Scan(&runID); err != nil {
		t.Fatal(err)
	}
	for _, id := range nodeIDs {
		if _, err := pool.Exec(t.Context(), `INSERT INTO precheck_results (run_id, node_id, position, check_id, title, status, message)
			VALUES ($1, $2, 0, 'memory', 'Memory', $3, 'Found.')`, runID, id, result); err != nil {
			t.Fatal(err)
		}
	}
}

// work starts a River client running the workers register adds, and returns a function that waits for the next job
// to end and says how.
func work(t *testing.T, pool *pgxpool.Pool, register func(*river.Workers)) func() river.EventKind {
	t.Helper()
	workers := river.NewWorkers()
	register(workers)
	client, err := jobs.NewClient(pool, workers)
	if err != nil {
		t.Fatal(err)
	}
	events, cancel := client.Subscribe(river.EventKindJobCompleted, river.EventKindJobCancelled, river.EventKindJobFailed)
	t.Cleanup(cancel)
	if err := client.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if err := client.Stop(ctx); err != nil {
			t.Errorf("stop worker: %v", err)
		}
	})
	return func() river.EventKind {
		t.Helper()
		select {
		case e := <-events:
			return e.Kind
		case <-time.After(15 * time.Second):
			t.Fatal("the job didn't finish")
			return ""
		}
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestStartNeedsACleanCheck(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	c := createCluster(t, pool, "prod", 1)
	cp, worker := c.Nodes[0].ID, c.Nodes[1].ID

	steps := []struct {
		name  string
		setup func()
		want  error
	}{
		{"never checked", func() {}, ErrNotChecked},
		{"checking", func() { checked(t, pool, c, "running", "passed") }, scope.ErrChecking},
		{"a check that couldn't run", func() {
			if _, err := pool.Exec(ctx, `UPDATE precheck_runs SET status = 'failed'`); err != nil {
				t.Fatal(err)
			}
		}, ErrNotChecked},
		{"a node added since", func() { checked(t, pool, c, "done", "passed", cp) }, ErrNotChecked},
		{"a failure", func() { checked(t, pool, c, "done", "failed", cp, worker) }, ErrChecksFailed},
	}
	for _, s := range steps {
		s.setup()
		if _, err := store.Start(ctx, c.ID); !errors.Is(err, s.want) {
			t.Errorf("%s: err = %v, want %v", s.name, err, s.want)
		}
	}
	if _, err := store.Start(ctx, uuid.New()); !errors.Is(err, ErrClusterNotFound) {
		t.Errorf("unknown cluster: err = %v", err)
	}

	// Warnings are fine
	checked(t, pool, c, "done", "warning", cp, worker)
	run, err := store.Start(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Only the control plane creates the cluster
	packages := Stage{ID: StagePackages, Title: "Packages", Status: StagePending, Changes: []Change{}}
	controlPlane := Stage{ID: StageControlPlane, Title: "Control plane", Status: StagePending, Changes: []Change{}}
	podNetwork := Stage{ID: StagePodNetwork, Title: "Pod network", Status: StagePending, Changes: []Change{}}
	join := Stage{ID: StageJoin, Title: "Join", Status: StagePending, Changes: []Change{}}
	if run.Status != RunQueued || len(run.Nodes) != 2 || run.Nodes[0].NodeID != cp ||
		!reflect.DeepEqual(run.Nodes[0].Stages, []Stage{packages, controlPlane, podNetwork}) || !reflect.DeepEqual(run.Nodes[1].Stages, []Stage{packages, join}) {
		t.Errorf("Start = %+v, want each node's stages pending, control plane first", run)
	}
	var kind string
	if err := pool.QueryRow(ctx, `SELECT kind FROM river.river_job WHERE args->>'runId' = $1`, run.ID.String()).Scan(&kind); err != nil || kind != "setup" {
		t.Errorf("job = %q, %v", kind, err)
	}
	if _, err := store.Start(ctx, c.ID); !errors.Is(err, scope.ErrSettingUp) {
		t.Errorf("second Start: err = %v, want scope.ErrSettingUp", err)
	}
	// Done, it stays: another setup would reset the control plane, so a rollback comes first
	if _, err := pool.Exec(ctx, `UPDATE setup_runs SET status = 'done', finished_at = now() WHERE id = $1`, run.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Start(ctx, c.ID); !errors.Is(err, ErrSetUp) {
		t.Errorf("Start after a done setup: err = %v, want ErrSetUp", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE setup_runs SET status = 'running', finished_at = NULL WHERE id = $1`, run.ID); err != nil {
		t.Fatal(err)
	}
	// While it sets up, the nodes aren't checked or fixed
	if _, err := precheck.NewStore(pool, inserter).Start(ctx, c.ID); !errors.Is(err, scope.ErrSettingUp) {
		t.Errorf("a check during setup: err = %v, want ErrSettingUp", err)
	}
	if latest, err := store.Latest(ctx, c.ID); err != nil || latest.ID != run.ID {
		t.Errorf("Latest = %+v, %v", latest, err)
	}
	// An upgrade since is a setup run of its own kind, not the cluster's setup
	if _, err := pool.Exec(ctx, `UPDATE setup_runs SET status = 'done' WHERE id = $1`, run.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO setup_runs (cluster_id, kind, from_release, to_release, mode)
		VALUES ($1, 'upgrade', '1.37.3', '1.37.4', 'one-at-a-time')`, c.ID); err != nil {
		t.Fatal(err)
	}
	if latest, err := store.Latest(ctx, c.ID); err != nil || latest.ID != run.ID {
		t.Errorf("Latest after an upgrade = %+v, %v", latest, err)
	}
	if _, err := store.Latest(ctx, uuid.New()); !errors.Is(err, ErrNoRun) {
		t.Errorf("Latest of another cluster: err = %v, want ErrNoRun", err)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestWorkerRecordsEachNodesStages(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	c := createCluster(t, pool, "prod", 2)
	cp, w1, w2 := c.Nodes[0], c.Nodes[1], c.Nodes[2]
	key := newSigner(t).PublicKey()
	// Velrod never logged in to worker-2, so it has no host key
	for _, n := range []nodes.Node{cp, w1} {
		if err := nodes.RecordHostKey(ctx, pool, n.ID, key); err != nil {
			t.Fatal(err)
		}
	}
	checked(t, pool, c, "done", "passed", cp.ID, w1.ID, w2.ID)

	machines := map[string]*fakeNode{cp.Address: newFakeNode(), w1.Address: newFakeNode()}
	signer := newSigner(t)
	w := NewWorker(NewStore(pool, nil), clusters.NewStore(pool), signerFunc(func() (ssh.Signer, error) { return signer, nil }))
	w.dial = func(_ context.Context, target remote.Target, s ssh.Signer, known ssh.PublicKey) (session, error) {
		if s != signer || known == nil {
			t.Errorf("dial got signer %v and host key %v", s, known)
		}
		return machines[target.Address], nil
	}
	// A second stage for every node, to see a node go through them in order
	withStages(t, map[string]string{StagePackages: "Packages", "later": "Later"}, map[nodes.Role][]string{
		nodes.RoleControlPlane: {StagePackages, "later"}, nodes.RoleWorker: {StagePackages, "later"},
	})
	// The control plane's stages each change something; worker-1's first fails after changing something
	cpChanges := map[string]Change{
		StagePackages: {Kind: ChangePackage, Name: "kubeadm", Value: "1.37.3-1.1"},
		"later":       {Kind: ChangePackageHeld, Name: "kubeadm", Value: "1.37.3-1.1"},
	}
	var mu sync.Mutex
	var ran []string
	w.stage = func(_ context.Context, r stageRun, stage string) ([]Change, error) {
		conn, n := r.conn, r.node
		if !conn.sudo {
			t.Error("the node logs in as ops, so it needs sudo")
		}
		mu.Lock()
		defer mu.Unlock()
		if conn.s != machines[n.Address] {
			t.Errorf("%s's stage got another node's connection", n.Name)
		}
		if n.ID == cp.ID {
			ran = append(ran, stage)
			return []Change{cpChanges[stage]}, nil
		}
		return []Change{{Kind: ChangeFile, Path: containerdUnit}}, errors.New("apt-get install failed")
	}
	next := work(t, pool, func(workers *river.Workers) { river.AddWorker(workers, w) })

	run, err := store.Start(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if kind := next(); kind != river.EventKindJobCompleted {
		t.Fatalf("job ended as %s", kind)
	}
	latest, err := store.Latest(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if latest.ID != run.ID || latest.Status != RunFailed || latest.Error != "Setup failed on worker-1 and worker-2." || latest.FinishedAt.IsZero() {
		t.Fatalf("Latest = %+v", latest)
	}
	got, later := map[uuid.UUID]Stage{}, map[uuid.UUID]Stage{}
	for _, n := range latest.Nodes {
		got[n.NodeID], later[n.NodeID] = n.Stages[0], n.Stages[1]
		if st := n.Stages[0]; st.StartedAt.IsZero() || st.FinishedAt.IsZero() {
			t.Errorf("%s's stage has no times: %+v", n.NodeID, st)
		}
	}
	// The control plane goes through its stages in order
	if !slices.Equal(ran, stages[nodes.RoleControlPlane]) {
		t.Errorf("the control plane ran %v", ran)
	}
	for _, st := range []Stage{got[cp.ID], later[cp.ID]} {
		if st.Status != StageDone || st.Error != "" || !reflect.DeepEqual(st.Changes, []Change{cpChanges[st.ID]}) {
			t.Errorf("control plane: %+v", st)
		}
	}
	// A node whose stage failed goes no further
	for _, id := range []uuid.UUID{w1.ID, w2.ID} {
		if st := later[id]; st.Status != StagePending || !st.StartedAt.IsZero() {
			t.Errorf("%s's stage after the failed one: %+v", id, st)
		}
	}
	// What a failed stage changed is kept, for undoing it
	if st := got[w1.ID]; st.Status != StageFailed || st.Error != "Apt-get install failed." || len(st.Changes) != 1 || st.Changes[0].Path != containerdUnit {
		t.Errorf("worker-1: %+v", st)
	}
	if st := got[w2.ID]; st.Status != StageFailed || !strings.HasPrefix(st.Error, "Velrod has no host key recorded for this server") || len(st.Changes) != 0 {
		t.Errorf("worker-2: %+v", st)
	}

	lines, err := store.Logs(ctx, run.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var log []string
	for _, l := range lines {
		log = append(log, string(l.Level)+" "+l.Message)
	}
	for _, line := range []string{"info Setting up cp-1, worker-1 and worker-2.", "success Packages: ready, after 1 change.",
		"success Later: ready, after 1 change.", "info Held kubeadm at 1.37.3-1.1, so upgrades leave it.",
		"info Installed kubeadm 1.37.3-1.1.", "error Packages: Apt-get install failed.", "error Setup failed on worker-1 and worker-2."} {
		if !slices.Contains(log, line) {
			t.Errorf("log lacks %q:\n%s", line, strings.Join(log, "\n"))
		}
	}
	if log[len(log)-1] != "error Setup failed on worker-1 and worker-2." {
		t.Errorf("the summary isn't last: %q", log[len(log)-1])
	}

	// A retry would take up only what's left: the workers' stages, not the control plane's
	left, err := store.remaining(ctx, run.ID)
	if err != nil || len(left) != 2 || len(left[cp.ID]) != 0 || !slices.Equal(left[w1.ID], stages[nodes.RoleWorker]) || !slices.Equal(left[w2.ID], stages[nodes.RoleWorker]) {
		t.Errorf("remaining = %v, %v", left, err)
	}
	// Once it's over, the nodes aren't checked or fixed again: the checks would take its changes for problems
	if _, err := precheck.NewStore(pool, inserter).Start(ctx, c.ID); !errors.Is(err, precheck.ErrSetUp) {
		t.Errorf("a check after setup: err = %v, want ErrSetUp", err)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestTryingAgainRunsWhatsLeft(t *testing.T) {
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
	// The control plane gets through, and the worker's join fails
	const join = "kubeadm join --config /dev/stdin"
	machines := map[string]*fakeNode{cp.Address: newFakeNode(), w1.Address: newFakeNode()}
	machines[w1.Address].fail[join] = "[ERROR FileAvailable--etc-kubernetes-kubelet.conf]\n"
	signer := newSigner(t)
	w := NewWorker(NewStore(pool, nil), clusters.NewStore(pool), signerFunc(func() (ssh.Signer, error) { return signer, nil }))
	w.dial = func(_ context.Context, target remote.Target, _ ssh.Signer, _ ssh.PublicKey) (session, error) {
		return machines[target.Address], nil
	}
	next := work(t, pool, func(workers *river.Workers) { river.AddWorker(workers, w) })
	first, err := store.Start(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if kind := next(); kind != river.EventKindJobCompleted {
		t.Fatalf("first job ended as %s", kind)
	}
	if failed, err := store.Latest(ctx, c.ID); err != nil || failed.Status != RunFailed {
		t.Fatalf("first run = %+v, %v", failed, err)
	}

	delete(machines[w1.Address].fail, join)
	before := len(machines[cp.Address].changed)
	second, err := store.Start(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	// It takes the failed run's place: the stages it got through stay done, and the rest wait, with what they changed
	if second.ID == first.ID || second.Status != RunQueued {
		t.Errorf("second run = %+v", second)
	}
	if _, err := store.Status(ctx, first.ID); !errors.Is(err, ErrRunNotFound) {
		t.Errorf("the failed run: err = %v, want it gone", err)
	}
	for _, st := range second.Nodes[0].Stages {
		if st.Status != StageDone {
			t.Errorf("control plane's %s = %s, want done", st.ID, st.Status)
		}
	}
	if st := second.Nodes[1].Stages; st[0].Status != StageDone || st[1].Status != StagePending || st[1].Error != "" || st[1].StartedAt != (time.Time{}) || len(st[1].Changes) == 0 {
		t.Errorf("worker's stages = %+v", st)
	}

	if kind := next(); kind != river.EventKindJobCompleted {
		t.Fatalf("second job ended as %s", kind)
	}
	if latest, err := store.Latest(ctx, c.ID); err != nil || latest.ID != second.ID || latest.Status != RunDone {
		t.Errorf("Latest = %+v, %v", latest, err)
	}
	// The control plane's cluster stays as it was
	for _, cmd := range machines[cp.Address].changed[before:] {
		if strings.HasPrefix(cmd, "kubeadm reset") || strings.HasPrefix(cmd, "kubeadm init") {
			t.Errorf("the control plane ran %q", cmd)
		}
	}
	// One log, with the failure, then the try that finished
	lines, err := store.Logs(ctx, second.ID, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var log []string
	for _, l := range lines {
		log = append(log, string(l.Level)+" "+l.Message)
	}
	failure := slices.Index(log, "error Setup failed on worker-1.")
	again := slices.Index(log, "info Trying again, from where it stopped: the stages that are done stay done, and the rest run again.")
	if failure < 0 || again < failure || log[len(log)-1] != "success Finished: every node is ready." {
		t.Errorf("log:\n%s", strings.Join(log, "\n"))
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestTryingAgainTakesInNewNodesAndRollbacks(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	c := createCluster(t, pool, "prod", 1)
	cp := c.Nodes[0]
	checked(t, pool, c, "done", "passed", cp.ID, c.Nodes[1].ID)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	// It failed once the control plane's packages were in
	failed := func(run Run) {
		t.Helper()
		exec(`UPDATE setup_runs SET status = 'failed', finished_at = now() WHERE id = $1`, run.ID)
		exec(`UPDATE setup_stages SET status = 'done' WHERE run_id = $1 AND node_id = $2 AND stage = $3`, run.ID, cp.ID, StagePackages)
	}
	pending := func(run Run) (n int) {
		for _, node := range run.Nodes {
			for _, st := range node.Stages {
				if st.Status == StagePending {
					n++
				}
			}
		}
		return n
	}
	first, err := store.Start(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	failed(first)

	// A worker without stages, as an older Velrod let one be added after a failed setup, gets them
	added, err := nodes.Insert(ctx, pool, nodes.New{ClusterID: c.ID, Role: nodes.RoleWorker, Name: "worker-2", Address: "prod-w2.example.com", SSHPort: 22, SSHUser: "ops"})
	if err != nil {
		t.Fatal(err)
	}
	checked(t, pool, c, "done", "passed", cp.ID, c.Nodes[1].ID, added.ID)
	second, err := store.Start(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Nodes) != 3 || second.Nodes[2].NodeID != added.ID || len(second.Nodes[2].Stages) != 2 || pending(second) != 6 {
		t.Errorf("second run = %+v, want the control plane's packages done and the rest pending", second)
	}

	// After a rollback that failed part way, some of what was done may be undone, so it all runs again
	failed(second)
	time.Sleep(2 * time.Millisecond)
	exec(`INSERT INTO rollbacks (cluster_id, step, status) VALUES ($1, 'setup', 'failed')`, c.ID)
	third, err := store.Start(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if pending(third) != 7 {
		t.Errorf("third run = %+v, want every stage pending", third)
	}
	// The failed run stays, for the next rollback to undo what it changed
	if status, err := store.Status(ctx, second.ID); err != nil || status != RunFailed {
		t.Errorf("the failed run: %s, %v", status, err)
	}
}

// withStages has setup's stages be these, with these titles, for the rest of the test.
func TestWorkerFailsTheRunOnABug(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	c := createCluster(t, pool, "buggy", 1)
	cp, w1 := c.Nodes[0], c.Nodes[1]
	key := newSigner(t).PublicKey()
	for _, n := range c.Nodes {
		if err := nodes.RecordHostKey(ctx, pool, n.ID, key); err != nil {
			t.Fatal(err)
		}
	}
	checked(t, pool, c, "done", "passed", cp.ID, w1.ID)
	machines := map[string]*fakeNode{cp.Address: newFakeNode(), w1.Address: newFakeNode()}
	signer := newSigner(t)
	w := NewWorker(NewStore(pool, nil), clusters.NewStore(pool), signerFunc(func() (ssh.Signer, error) { return signer, nil }))
	w.dial = func(_ context.Context, target remote.Target, _ ssh.Signer, _ ssh.PublicKey) (session, error) {
		return machines[target.Address], nil
	}
	withStages(t, map[string]string{StagePackages: "Packages"}, map[nodes.Role][]string{
		nodes.RoleControlPlane: {StagePackages}, nodes.RoleWorker: {StagePackages},
	})
	// The worker's stage hits a bug, in the goroutine that sets the worker up
	w.stage = func(_ context.Context, r stageRun, _ string) ([]Change, error) {
		if r.node.ID == w1.ID {
			var changes map[string]Change
			changes["oops"] = Change{}
		}
		return nil, nil
	}
	run, err := store.Start(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	attempt := func(n int) error {
		return w.Work(ctx, &river.Job[Args]{JobRow: &rivertype.JobRow{Attempt: n, MaxAttempts: 3}, Args: Args{RunID: run.ID}})
	}
	stages := func() map[uuid.UUID]StageStatus {
		latest, err := store.Latest(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		out := map[uuid.UUID]StageStatus{}
		for _, n := range latest.Nodes {
			out[n.NodeID] = n.Stages[0].Status
		}
		return out
	}

	// River tries again, with the worker's stage where it stopped
	const bug = "a bug stopped it (assignment to entry in nil map)"
	if err := attempt(1); err == nil || err.Error() != bug {
		t.Fatalf("first attempt: err = %v", err)
	}
	if latest, _ := store.Latest(ctx, c.ID); latest.Status != RunRunning || stages()[cp.ID] != StageDone {
		t.Errorf("after the first attempt: %+v, stages %v", latest, stages())
	}
	// The last fails the run, and the stage it left running, which trying again picks up
	var cancel *river.JobCancelError
	if err := attempt(3); !errors.As(err, &cancel) {
		t.Fatalf("last attempt: err = %v", err)
	}
	latest, err := store.Latest(ctx, c.ID)
	if err != nil || latest.Status != RunFailed || latest.Error != "Velrod couldn't finish the setup: "+bug+"." || stages()[w1.ID] != StageFailed {
		t.Errorf("after the last attempt: %+v, %v, stages %v", latest, err, stages())
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestWorkersGoOnWhenTheControlPlaneHitsABug(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	c := createCluster(t, pool, "buggy", 1)
	cp, w1 := c.Nodes[0], c.Nodes[1]
	key := newSigner(t).PublicKey()
	for _, n := range c.Nodes {
		if err := nodes.RecordHostKey(t.Context(), pool, n.ID, key); err != nil {
			t.Fatal(err)
		}
	}
	checked(t, pool, c, "done", "passed", cp.ID, w1.ID)
	machines := map[string]*fakeNode{cp.Address: newFakeNode(), w1.Address: newFakeNode()}
	signer := newSigner(t)
	w := NewWorker(NewStore(pool, nil), clusters.NewStore(pool), signerFunc(func() (ssh.Signer, error) { return signer, nil }))
	w.dial = func(_ context.Context, target remote.Target, _ ssh.Signer, _ ssh.PublicKey) (session, error) {
		return machines[target.Address], nil
	}
	// The worker joins once the control plane's stage is done, which hits a bug
	withStages(t, map[string]string{StagePackages: "Packages", StageJoin: "Join"}, map[nodes.Role][]string{
		nodes.RoleControlPlane: {StagePackages}, nodes.RoleWorker: {StageJoin},
	})
	w.stage = func(_ context.Context, r stageRun, _ string) ([]Change, error) {
		if r.node.ID == cp.ID {
			var changes map[string]Change
			changes["oops"] = Change{}
		}
		return nil, nil
	}
	run, err := store.Start(t.Context(), c.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Far shorter than the job's real limit, which the worker would otherwise wait out
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	started := time.Now()
	err = w.Work(ctx, &river.Job[Args]{JobRow: &rivertype.JobRow{Attempt: 1, MaxAttempts: 3}, Args: Args{RunID: run.ID}})
	if took := time.Since(started); err == nil || err.Error() != "a bug stopped it (assignment to entry in nil map)" || took > 10*time.Second {
		t.Errorf("err = %v after %s, want the bug, at once", err, took.Round(time.Millisecond))
	}
	// Rather than wait on, the worker says why it can't join
	latest, err := store.Latest(t.Context(), c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if st := latest.Nodes[1].Stages[0]; st.Status != StageFailed || st.Error != "The control plane, cp-1, isn't set up, so this node can't join the cluster." {
		t.Errorf("worker's join = %+v", st)
	}
}

func withStages(t *testing.T, titles map[string]string, byRole map[nodes.Role][]string) {
	t.Helper()
	before, beforeTitles := stages, stageTitles
	stages, stageTitles = byRole, titles
	t.Cleanup(func() { stages, stageTitles = before, beforeTitles })
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestWorkersWaitForTheControlPlane(t *testing.T) {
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
	// kubeadm init fails on the control plane, so there's no cluster to join
	machines := map[string]*fakeNode{cp.Address: newFakeNode(), w1.Address: newFakeNode()}
	machines[cp.Address].fail["kubeadm init --config /dev/stdin --skip-token-print"] = "[ERROR Port-6443]: Port 6443 is in use\n"
	signer := newSigner(t)
	w := NewWorker(NewStore(pool, nil), clusters.NewStore(pool), signerFunc(func() (ssh.Signer, error) { return signer, nil }))
	w.dial = func(_ context.Context, target remote.Target, _ ssh.Signer, _ ssh.PublicKey) (session, error) {
		return machines[target.Address], nil
	}
	next := work(t, pool, func(workers *river.Workers) { river.AddWorker(workers, w) })

	run, err := store.Start(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if kind := next(); kind != river.EventKindJobCompleted {
		t.Fatalf("job ended as %s", kind)
	}
	latest, err := store.Latest(ctx, c.ID)
	if err != nil || latest.ID != run.ID || latest.Error != "Setup failed on cp-1 and worker-1." {
		t.Fatalf("Latest = %+v, %v", latest, err)
	}
	// The worker's packages went in alongside, and its join waited, then failed, saying why
	worker := latest.Nodes[1].Stages
	if worker[0].Status != StageDone || worker[1].Status != StageFailed || worker[1].Error != "The control plane, cp-1, isn't set up, so this node can't join the cluster." {
		t.Errorf("worker-1's stages: %+v", worker)
	}
	if machines[w1.Address].joinConfig != "" || len(machines[cp.Address].tokens) != 0 {
		t.Errorf("worker joined with %q; tokens %q", machines[w1.Address].joinConfig, machines[cp.Address].tokens)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestSetupsRecordWhoAskedForThem(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	ada := databasetest.Requester(t, pool, "Ada Lovelace")
	c := createCluster(t, pool, "prod", 1)
	checked(t, pool, c, "done", "passed", c.Nodes[0].ID, c.Nodes[1].ID)

	run, err := store.Start(actor.With(t.Context(), ada), c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if run.RequestedBy != ada {
		t.Fatalf("Start recorded %+v, want Ada", run.RequestedBy)
	}
	if latest, err := store.Latest(t.Context(), c.ID); err != nil || latest.RequestedBy.Name != "Ada Lovelace" {
		t.Fatalf("Latest = %+v, %v", latest.RequestedBy, err)
	}
}
