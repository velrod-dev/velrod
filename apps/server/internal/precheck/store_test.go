package precheck

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"maps"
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
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

func createCluster(t *testing.T, pool *pgxpool.Pool, name string, list ...nodes.New) clusters.Cluster {
	t.Helper()
	if len(list) == 0 {
		list = []nodes.New{
			{Role: nodes.RoleControlPlane, Name: "cp-1", Address: name + "-cp.example.com", SSHPort: 22, SSHUser: "root"},
			{Role: nodes.RoleWorker, Name: "worker-1", Address: name + "-w1.example.com", SSHPort: 22, SSHUser: "root"},
		}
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

// signerFunc gives a fixed signer, or an error.
type signerFunc func() (ssh.Signer, error)

func (f signerFunc) Signer(context.Context) (ssh.Signer, error) { return f() }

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

// work starts a River client running w, and returns a function that waits for the next job to end
// and reports how: completed or cancelled.
func work(t *testing.T, pool *pgxpool.Pool, w *Worker) func() river.EventKind {
	t.Helper()
	return workWith(t, pool, func(workers *river.Workers) { river.AddWorker(workers, w) })
}

// workWith starts a River client running the workers register adds, and returns a function that waits for the next
// job to end and says how.
func workWith(t *testing.T, pool *pgxpool.Pool, register func(*river.Workers)) func() river.EventKind {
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
func TestStartQueuesOneRunAtATime(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	c := createCluster(t, pool, "prod")

	if _, err := store.Latest(ctx, c.ID); !errors.Is(err, ErrNoRun) {
		t.Errorf("Latest before any run: err = %v, want ErrNoRun", err)
	}
	run, err := store.Start(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != RunQueued || run.ClusterID != c.ID || !run.StartedAt.IsZero() {
		t.Errorf("Start = %+v, want a queued run of the cluster", run)
	}
	var kind, args string
	if err := pool.QueryRow(ctx, `SELECT kind, args->>'runId' FROM river.river_job`).Scan(&kind, &args); err != nil {
		t.Fatal(err)
	}
	if kind != "precheck" || args != run.ID.String() {
		t.Errorf("job = %s %s, want precheck for run %s", kind, args, run.ID)
	}

	if _, err := store.Start(ctx, c.ID); !errors.Is(err, scope.ErrChecking) {
		t.Errorf("second Start: err = %v, want scope.ErrChecking", err)
	}
	if _, err := store.Start(ctx, uuid.New()); !errors.Is(err, ErrClusterNotFound) {
		t.Errorf("Start of an unknown cluster: err = %v, want ErrClusterNotFound", err)
	}
	// Another cluster has its own runs
	if _, err := store.Start(ctx, createCluster(t, pool, "staging").ID); err != nil {
		t.Errorf("Start of another cluster: %v", err)
	}

	latest, err := store.Latest(ctx, c.ID)
	if err != nil || latest.ID != run.ID || latest.Status != RunQueued || len(latest.Nodes) != 0 {
		t.Errorf("Latest = %+v, %v; want the queued run, without results", latest, err)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestWorkerStoresResultsAndHostKeys(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	c := createCluster(t, pool, "prod")
	cp, worker := c.Nodes[0], c.Nodes[1]
	signer := newSigner(t)
	firstKey, secondKey := newSigner(t).PublicKey(), newSigner(t).PublicKey()

	// The control plane presents firstKey, then secondKey; the worker can't be reached
	var mu sync.Mutex
	var seen []map[uuid.UUID]ssh.PublicKey
	presented := firstKey
	w := NewWorker(NewStore(pool, nil), clusters.NewStore(pool), signerFunc(func() (ssh.Signer, error) { return signer, nil }))
	w.check = func(_ context.Context, s ssh.Signer, got clusters.Cluster, known map[uuid.UUID]ssh.PublicKey, log Logger) []NodeReport {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, known)
		if s != signer || got.ID != c.ID || len(got.Nodes) != 2 {
			t.Errorf("check got signer %v and cluster %+v", s, got)
		}
		log(cp.ID, LevelInfo, "Connecting.")
		log(worker.ID, LevelError, "SSH login: refused")
		return []NodeReport{
			// Reported worker first: the stored results still list the control plane first
			{NodeID: worker.ID, Results: []Result{{Check: "login", Title: "SSH login", Status: Failed, Message: "refused"}}},
			{NodeID: cp.ID, HostKey: presented, Results: []Result{
				{Check: "login", Title: "SSH login", Status: Passed, Message: "Logged in."},
				result("swap", "Swap", Warning, "On.").withFix("Turns it off.", false, "swapoff -a"),
				{Check: "ports", Title: "Ports", Status: Failed, Message: "Taken."},
				result("identity", "Unique identity", Warning, "Cloned.").withFix("Renews it.", true, "systemd-machine-id-setup", "true"),
			}},
		}
	}
	next := work(t, pool, w)

	run, err := store.Start(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if kind := next(); kind != river.EventKindJobCompleted {
		t.Fatalf("job ended as %s, want completed", kind)
	}
	latest, err := store.Latest(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if latest.ID != run.ID || latest.Status != RunDone || latest.StartedAt.IsZero() || latest.FinishedAt.Before(latest.StartedAt) {
		t.Fatalf("Latest = %+v, want the run done, with its times", latest)
	}
	if len(latest.Nodes) != 2 || latest.Nodes[0].NodeID != cp.ID || latest.Nodes[1].NodeID != worker.ID {
		t.Fatalf("Latest nodes = %+v, want the control plane, then the worker", latest.Nodes)
	}
	var checks []string
	for _, r := range latest.Nodes[0].Results {
		checks = append(checks, string(r.Status)+" "+r.Check)
	}
	if strings.Join(checks, ", ") != "passed login, warning swap, failed ports, warning identity" {
		t.Errorf("control plane results = %v, in the order they ran", checks)
	}
	results := latest.Nodes[0].Results
	if r := results[2]; r.Title != "Ports" || r.Message != "Taken." || r.Fix != nil {
		t.Errorf("result = %+v, want no fix", r)
	}
	// Each fix comes back as stored, its own and whole, between results without one
	fixes := []*Fix{results[1].Fix, results[3].Fix}
	if !reflect.DeepEqual(fixes, []*Fix{{Summary: "Turns it off.", Commands: []string{"swapoff -a"}}, {Summary: "Renews it.", Commands: []string{"systemd-machine-id-setup", "true"}, Restart: true}}) {
		t.Errorf("fixes = %+v", fixes)
	}

	// The worker's own lines frame the checks' lines; the summary comes before the run is done
	lines, err := store.Logs(ctx, run.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for i, l := range lines {
		if i > 0 && (l.ID <= lines[i-1].ID || l.Time.Before(lines[i-1].Time)) {
			t.Errorf("line %d isn't after the one before it", i)
		}
		node := "run"
		switch l.NodeID {
		case cp.ID:
			node = "cp"
		case worker.ID:
			node = "worker"
		}
		got = append(got, node+" "+string(l.Level)+" "+l.Message)
	}
	want := []string{
		"run info Checking cp-1 and worker-1.",
		"cp info Connecting.",
		"worker error SSH login: refused",
		"run error Finished: 1 passed, 2 warnings and 2 failed.",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("log =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if after, err := store.Logs(ctx, run.ID, lines[1].ID, 1); err != nil || len(after) != 1 || after[0].ID != lines[2].ID {
		t.Errorf("Logs after the second line, one at most = %+v, %v; want the third line", after, err)
	}
	if status, err := store.Status(ctx, run.ID); err != nil || status != RunDone {
		t.Errorf("Status = %s, %v; want done", status, err)
	}
	if _, err := store.Status(ctx, uuid.New()); !errors.Is(err, ErrRunNotFound) {
		t.Errorf("Status of an unknown run: err = %v, want ErrRunNotFound", err)
	}

	// A second run gets the recorded key, and a different one presented then doesn't replace it
	mu.Lock()
	presented = secondKey
	mu.Unlock()
	if _, err := store.Start(ctx, c.ID); err != nil {
		t.Fatalf("Start after the first run finished: %v", err)
	}
	if kind := next(); kind != river.EventKindJobCompleted {
		t.Fatalf("second job ended as %s, want completed", kind)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 || len(seen[0]) != 0 || seen[1][cp.ID] == nil || string(seen[1][cp.ID].Marshal()) != string(firstKey.Marshal()) {
		t.Errorf("known host keys passed to the checks = %v, want none, then the control plane's first key", seen)
	}
	keys, err := nodes.HostKeys(ctx, pool, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || string(keys[cp.ID].Marshal()) != string(firstKey.Marshal()) {
		t.Errorf("recorded host keys = %v, want only the control plane's first key", keys)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestWorkerFailsRunWithoutSSHKey(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	c := createCluster(t, pool, "prod")
	w := NewWorker(NewStore(pool, nil), clusters.NewStore(pool), signerFunc(func() (ssh.Signer, error) {
		return nil, errors.New("wrong encryption key")
	}))
	w.check = func(context.Context, ssh.Signer, clusters.Cluster, map[uuid.UUID]ssh.PublicKey, Logger) []NodeReport {
		t.Error("the nodes were checked without an SSH key")
		return nil
	}
	next := work(t, pool, w)

	if _, err := store.Start(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	// Cancelled, not retried: trying again wouldn't help
	if kind := next(); kind != river.EventKindJobCancelled {
		t.Fatalf("job ended as %s, want cancelled", kind)
	}
	latest, err := store.Latest(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if latest.Status != RunFailed || latest.Error != "Velrod couldn't read its SSH key: wrong encryption key." || latest.FinishedAt.IsZero() {
		t.Errorf("Latest = %+v, want a failed run saying why", latest)
	}
	if lines, err := store.Logs(ctx, latest.ID, 0, 10); err != nil || len(lines) != 1 || lines[0].Level != LevelError || lines[0].Message != latest.Error {
		t.Errorf("log = %+v, %v; want one error line saying why", lines, err)
	}
	if _, err := store.Start(ctx, c.ID); err != nil {
		t.Errorf("Start after a failed run: %v", err)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestWorkerSkipsDeletedCluster(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := createCluster(t, pool, "prod")
	if _, err := NewStore(pool, inserter).Start(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	// Deleted before the worker gets to it, taking the run with it
	if _, err := pool.Exec(ctx, `DELETE FROM clusters WHERE id = $1`, c.ID); err != nil {
		t.Fatal(err)
	}
	var runs int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM precheck_runs`).Scan(&runs); err != nil || runs != 0 {
		t.Fatalf("runs left = %d, %v", runs, err)
	}

	w := NewWorker(NewStore(pool, nil), clusters.NewStore(pool), signerFunc(func() (ssh.Signer, error) { return newSigner(t), nil }))
	w.check = func(context.Context, ssh.Signer, clusters.Cluster, map[uuid.UUID]ssh.PublicKey, Logger) []NodeReport {
		t.Error("a deleted cluster was checked")
		return nil
	}
	if kind := work(t, pool, w)(); kind != river.EventKindJobCompleted {
		t.Errorf("job ended as %s, want completed with nothing to do", kind)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestRunStartsOnItsFirstAttempt(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	run, err := store.Start(ctx, createCluster(t, pool, "prod").ID)
	if err != nil {
		t.Fatal(err)
	}
	started := func() time.Time {
		t.Helper()
		if _, _, _, err := store.begin(ctx, run.ID); err != nil {
			t.Fatal(err)
		}
		latest, err := store.Latest(ctx, run.ClusterID)
		if err != nil {
			t.Fatal(err)
		}
		return latest.StartedAt
	}
	// A retry keeps when the run started, which its fixes say they ran at and its duration counts from
	first := started()
	time.Sleep(10 * time.Millisecond)
	if again := started(); !again.Equal(first) {
		t.Errorf("started at %s, then %s on a retry", first, again)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestWorkerFailsRunOnLastAttempt(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	run, err := store.Start(ctx, createCluster(t, pool, "prod").ID)
	if err != nil {
		t.Fatal(err)
	}
	w := NewWorker(NewStore(pool, nil), clusters.NewStore(pool), nil)
	job := func(attempt int) *river.Job[Args] {
		return &river.Job[Args]{JobRow: &rivertype.JobRow{Attempt: attempt, MaxAttempts: 3}, Args: Args{RunID: run.ID}}
	}
	cause := errors.New("connection reset")

	if err := w.retryOrFail(ctx, job(2), cause); err != cause {
		t.Errorf("before the last attempt: err = %v, want the cause, for River to retry", err)
	}
	if latest, _ := store.Latest(ctx, run.ClusterID); latest.Status != RunQueued {
		t.Errorf("status before the last attempt = %s, want it unchanged", latest.Status)
	}

	err = w.retryOrFail(ctx, job(3), cause)
	if _, ok := errors.AsType[*river.JobCancelError](err); !ok {
		t.Errorf("on the last attempt: err = %v, want the job cancelled", err)
	}
	latest, err := store.Latest(ctx, run.ClusterID)
	if err != nil {
		t.Fatal(err)
	}
	if latest.Status != RunFailed || latest.Error != "Velrod couldn't finish the checks: connection reset." {
		t.Errorf("Latest = %+v, want a failed run saying why", latest)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestWorkerStoppedOnLastAttempt(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	run, err := store.Start(t.Context(), createCluster(t, pool, "prod").ID)
	if err != nil {
		t.Fatal(err)
	}
	w := NewWorker(NewStore(pool, nil), clusters.NewStore(pool), signerFunc(func() (ssh.Signer, error) { return newSigner(t), nil }))
	stop := func() {}
	w.check = func(ctx context.Context, _ ssh.Signer, _ clusters.Cluster, _ map[uuid.UUID]ssh.PublicKey, _ Logger) []NodeReport {
		stop()
		<-ctx.Done()
		return nil
	}
	last := &river.Job[Args]{JobRow: &rivertype.JobRow{Attempt: 3, MaxAttempts: 3}, Args: Args{RunID: run.ID}}

	// The worker shutting down leaves the run to River, which puts the job back without counting the attempt
	ctx, cancel := context.WithCancel(t.Context())
	stop = cancel
	if err := w.Work(ctx, last); !errors.Is(err, context.Canceled) {
		t.Errorf("stopping: err = %v, want the cancellation, for River to put the job back", err)
	}
	if latest, _ := store.Latest(t.Context(), run.ClusterID); latest.Status != RunRunning {
		t.Errorf("status after stopping = %s, want it still running", latest.Status)
	}

	// The job's time running out fails the run, though the job's context is done
	stop = func() {}
	ctx, cancel = context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, ok := errors.AsType[*river.JobCancelError](w.Work(ctx, last)); !ok {
		t.Error("timed out: want the job cancelled")
	}
	latest, err := store.Latest(t.Context(), run.ClusterID)
	if err != nil || latest.Status != RunFailed || latest.Error != "Velrod couldn't finish the checks: context deadline exceeded." {
		t.Errorf("Latest = %+v, %v, want a failed run", latest, err)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestWorkerFailsRunOnABug(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	run, err := store.Start(ctx, createCluster(t, pool, "prod").ID)
	if err != nil {
		t.Fatal(err)
	}
	w := NewWorker(NewStore(pool, nil), clusters.NewStore(pool), signerFunc(func() (ssh.Signer, error) { return newSigner(t), nil }))
	w.check = func(context.Context, ssh.Signer, clusters.Cluster, map[uuid.UUID]ssh.PublicKey, Logger) []NodeReport {
		var results map[string]Result
		results["memory"] = Result{}
		return nil
	}
	// The last attempt fails the run, rather than leave it running
	err = w.Work(ctx, &river.Job[Args]{JobRow: &rivertype.JobRow{Attempt: 3, MaxAttempts: 3}, Args: Args{RunID: run.ID}})
	if _, ok := errors.AsType[*river.JobCancelError](err); !ok {
		t.Errorf("err = %v, want the job cancelled", err)
	}
	latest, err := store.Latest(ctx, run.ClusterID)
	if err != nil || latest.Status != RunFailed || latest.Error != "Velrod couldn't finish the checks: a bug stopped it (assignment to entry in nil map)." {
		t.Errorf("Latest = %+v, %v", latest, err)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestFixesRunFromTheLatestResults(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	c := createCluster(t, pool, "prod")
	cp, worker := c.Nodes[0], c.Nodes[1]
	signer, key, renewed := newSigner(t), newSigner(t).PublicKey(), newSigner(t).PublicKey()

	clock := Fix{Summary: "Turns time sync on.", Commands: []string{"timedatectl set-ntp true"}}
	identity := Fix{Summary: "Renews it.", Commands: []string{"systemd-machine-id-setup"}, Restart: true}
	swap := Fix{Summary: "Turns swap off.", Commands: []string{"swapoff -a"}}
	var mu sync.Mutex
	var steps []string
	var applied []RunFix
	var checkedWith map[uuid.UUID]ssh.PublicKey
	w := NewWorker(NewStore(pool, nil), clusters.NewStore(pool), signerFunc(func() (ssh.Signer, error) { return signer, nil }))
	w.check = func(_ context.Context, _ ssh.Signer, _ clusters.Cluster, known map[uuid.UUID]ssh.PublicKey, _ Logger) []NodeReport {
		mu.Lock()
		defer mu.Unlock()
		steps = append(steps, "check")
		checkedWith = maps.Clone(known)
		return []NodeReport{
			{NodeID: worker.ID, HostKey: key, Results: []Result{
				result("identity", "Unique identity", Warning, "Cloned.").withFix(identity.Summary, true, identity.Commands...),
				result("swap", "Swap", Warning, "On.").withFix(swap.Summary, false, swap.Commands...),
			}},
			{NodeID: cp.ID, HostKey: key, Results: []Result{
				result("clock", "Clock", Warning, "Off.").withFix(clock.Summary, false, clock.Commands...),
				result("address", "Cluster address", Warning, "From DHCP."),
			}},
		}
	}
	w.fix = func(_ context.Context, s ssh.Signer, _ clusters.Cluster, known map[uuid.UUID]ssh.PublicKey, fixes []RunFix, _ Logger) Applied {
		mu.Lock()
		defer mu.Unlock()
		steps = append(steps, "fix")
		applied = slices.Clone(fixes)
		if s != signer || known[cp.ID] == nil || known[worker.ID] == nil {
			t.Errorf("fix got signer %v and host keys %v", s, known)
		}
		// As when a fix makes the worker new SSH host keys
		// Every fix ran, the last failing part way
		return Applied{Ran: []int{0, 1, 2}, Done: []int{0, 1}, Renewed: map[uuid.UUID]ssh.PublicKey{worker.ID: renewed}}
	}
	next := work(t, pool, w)

	first, err := store.Start(ctx, c.ID)
	if err != nil || len(first.Fixes) != 0 {
		t.Fatalf("Start = %+v, %v; want a run without fixes", first, err)
	}
	if kind := next(); kind != river.EventKindJobCompleted {
		t.Fatalf("check ended as %s", kind)
	}

	// Picked in any order, and one twice, they run once each in the order the results came, control plane first
	run, err := store.StartFixes(ctx, first.ID, []FixPick{{worker.ID, "swap"}, {cp.ID, "clock"}, {worker.ID, "identity"}, {worker.ID, "swap"}})
	want := []RunFix{{NodeID: cp.ID, Check: "clock", Title: "Clock", Fix: clock}, {NodeID: worker.ID, Check: "identity", Title: "Unique identity", Fix: identity},
		{NodeID: worker.ID, Check: "swap", Title: "Swap", Fix: swap}}
	if err != nil || run.Status != RunQueued || !reflect.DeepEqual(run.Fixes, want) {
		t.Fatalf("StartFixes = %+v, %v; want a queued run of %+v", run, err, want)
	}
	var fixing bool
	if err := pool.QueryRow(ctx, `SELECT coalesce((args->>'fixing')::bool, false) FROM river.river_job WHERE args->>'runId' = $1`, run.ID.String()).Scan(&fixing); err != nil || !fixing {
		t.Errorf("the job's fixing = %v, %v; want true, for its longer timeout", fixing, err)
	}
	if _, err := store.StartFixes(ctx, first.ID, []FixPick{{worker.ID, "swap"}}); !errors.Is(err, scope.ErrChecking) {
		t.Errorf("StartFixes while a run waits: err = %v, want scope.ErrChecking", err)
	}
	if kind := next(); kind != river.EventKindJobCompleted {
		t.Fatalf("fix run ended as %s", kind)
	}

	// It applied the fixes, then checked, knowing the worker by its new host key, which it recorded
	mu.Lock()
	if !slices.Equal(steps, []string{"check", "fix", "check"}) || !reflect.DeepEqual(applied, want) {
		t.Errorf("steps = %v, applied %+v", steps, applied)
	}
	if !sameKey(checkedWith[worker.ID], renewed) || !sameKey(checkedWith[cp.ID], key) {
		t.Errorf("the check after the fixes knew the nodes by %v", checkedWith)
	}
	mu.Unlock()
	if recorded, err := nodes.HostKeys(ctx, pool, c.ID); err != nil || !sameKey(recorded[worker.ID], renewed) || !sameKey(recorded[cp.ID], key) {
		t.Errorf("recorded host keys = %v, %v; want the worker's new one", recorded, err)
	}
	latest, err := store.Latest(ctx, c.ID)
	// Each fix whose commands ran is recorded as having run, for a rollback to undo
	ran := slices.Clone(want)
	for i := range ran {
		ran[i].Ran = true
	}
	if err != nil || latest.ID != run.ID || latest.Status != RunDone || !reflect.DeepEqual(latest.Fixes, ran) || len(latest.Nodes) != 2 {
		t.Errorf("Latest = %+v, %v; want the fix run, done, with its fixes and results", latest, err)
	}
	lines, err := store.Logs(ctx, run.ID, 0, 100)
	if err != nil || len(lines) < 2 || lines[0].Message != "Running 3 fixes, as allowed." || lines[1].Message != "Checking cp-1 and worker-1." {
		t.Errorf("log = %+v, %v; want the fixes announced before the checks", lines, err)
	}

	// The first run's results are out of date now
	if _, err := store.StartFixes(ctx, first.ID, []FixPick{{worker.ID, "swap"}}); !errors.Is(err, ErrStale) {
		t.Errorf("StartFixes from an older run: err = %v, want ErrStale", err)
	}
	for name, picks := range map[string][]FixPick{
		"a result without a fix": {{cp.ID, "address"}},
		"an unknown node":        {{uuid.New(), "swap"}},
		"nothing":                nil,
	} {
		if _, err := store.StartFixes(ctx, run.ID, picks); !errors.Is(err, ErrNoFix) {
			t.Errorf("StartFixes of %s: err = %v, want ErrNoFix", name, err)
		}
	}
	if _, err := store.StartFixes(ctx, uuid.New(), []FixPick{{worker.ID, "swap"}}); !errors.Is(err, ErrRunNotFound) {
		t.Errorf("StartFixes from an unknown run: err = %v, want ErrRunNotFound", err)
	}
}

func sameKey(a, b ssh.PublicKey) bool {
	return a != nil && b != nil && bytes.Equal(a.Marshal(), b.Marshal())
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestStartSeesASetupStartedWhileItWaits(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := createCluster(t, pool, "prod")
	// A setup starts, holding the cluster as it records itself
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT 1 FROM clusters WHERE id = $1 FOR UPDATE`, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO setup_runs (cluster_id) VALUES ($1)`, c.ID); err != nil {
		t.Fatal(err)
	}
	// A check started meanwhile waits for the cluster, then sees the setup
	started := make(chan error, 1)
	go func() {
		_, err := NewStore(pool, inserter).Start(ctx, c.ID)
		started <- err
	}()
	time.Sleep(300 * time.Millisecond)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-started; !errors.Is(err, scope.ErrSettingUp) {
		t.Errorf("err = %v, want scope.ErrSettingUp", err)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestRunsRecordWhoAskedForThem(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	ada := databasetest.Requester(t, pool, "Ada Lovelace")
	c := createCluster(t, pool, "prod")

	run, err := store.Start(actor.With(t.Context(), ada), c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if run.RequestedBy != ada {
		t.Fatalf("Start recorded %+v, want Ada", run.RequestedBy)
	}
	// Removing the account keeps the name it had
	if _, err := pool.Exec(t.Context(), `DELETE FROM users WHERE id = $1`, ada.ID.UUID); err != nil {
		t.Fatal(err)
	}
	if latest, err := store.Latest(t.Context(), c.ID); err != nil || latest.RequestedBy != (actor.Actor{Name: "Ada Lovelace"}) {
		t.Fatalf("Latest = %+v, %v, want Ada's name alone", latest.RequestedBy, err)
	}
	// A context that acts for no one records no one
	other, err := store.Start(t.Context(), createCluster(t, pool, "staging").ID)
	if err != nil || other.RequestedBy != (actor.Actor{}) {
		t.Fatalf("Start for no one recorded %+v, %v", other.RequestedBy, err)
	}
}
