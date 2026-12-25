package setup

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/rollback"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
	"github.com/velrod-dev/velrod/apps/server/internal/services"
)

// upgradeLab is a cluster of a control plane and two workers, set up at 1.36, with an UpgradeWorker whose stages a
// test decides, and which records each stage it ran as "node:stage", in order.
type upgradeLab struct {
	pool     *pgxpool.Pool
	inserter *river.Client[pgx.Tx]
	cluster  clusters.Cluster
	worker   *UpgradeWorker
	next     func() river.EventKind

	mu  sync.Mutex
	ran []string
	// stage is what a stage does, after it's recorded
	stage func(n nodes.Node, stage string) error
}

func newUpgradeLab(t *testing.T) *upgradeLab {
	t.Helper()
	pool := databasetest.NewMigrated(t)
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := createCluster(t, pool, "prod", 2)
	if _, err := pool.Exec(t.Context(), `UPDATE clusters SET kubernetes_version = '1.36' WHERE id = $1`, c.ID); err != nil {
		t.Fatal(err)
	}
	setUpCluster(t, pool, c)
	key := newSigner(t).PublicKey()
	for _, n := range c.Nodes {
		if err := nodes.RecordHostKey(t.Context(), pool, n.ID, key); err != nil {
			t.Fatal(err)
		}
	}
	l := &upgradeLab{pool: pool, inserter: inserter, cluster: c, stage: func(nodes.Node, string) error { return nil }}
	signer := newSigner(t)
	l.worker = NewUpgradeWorker(NewStore(pool, nil), clusters.NewStore(pool), signerFunc(func() (ssh.Signer, error) { return signer, nil }))
	l.worker.dial = func(context.Context, remote.Target, ssh.Signer, ssh.PublicKey) (session, error) {
		return newFakeNode(), nil
	}
	l.worker.stage = func(_ *upgrade, _ context.Context, r stageRun, stage string) ([]Change, error) {
		l.mu.Lock()
		l.ran = append(l.ran, r.node.Name+":"+stage)
		do := l.stage
		l.mu.Unlock()
		return []Change{{Kind: ChangeUpgrade, Name: stage}}, do(r.node, stage)
	}
	l.next = work(t, pool, func(workers *river.Workers) { river.AddWorker(workers, l.worker) })
	return l
}

// queue queues an upgrade from 1.36.8 to 1.37.4, as Start does once the plan has no problems.
func (l *upgradeLab) queue(t *testing.T, mode UpgradeMode) uuid.UUID {
	t.Helper()
	ctx := t.Context()
	tx, err := l.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var id uuid.UUID
	if err := tx.QueryRow(ctx, `INSERT INTO setup_runs (cluster_id, kind, from_release, to_release, mode) VALUES ($1, 'upgrade', '1.36.8', '1.37.4', $2)
		RETURNING id`, l.cluster.ID, mode).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if err := insertStages(ctx, tx, id, l.cluster.ID, upgradeStages); err != nil {
		t.Fatal(err)
	}
	if _, err := l.inserter.InsertTx(ctx, tx, UpgradeArgs{RunID: id, Workers: 2, Mode: mode}, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return id
}

func (l *upgradeLab) latest(t *testing.T) UpgradeRun {
	t.Helper()
	r, err := (&Upgrades{access{store: NewStore(l.pool, nil)}}).Latest(t.Context(), l.cluster.ID)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// at is where the stage ran, -1 if it didn't
func (l *upgradeLab) at(name, stage string) int {
	return slices.Index(l.ran, name+":"+stage)
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestUpgradeOneAtATime(t *testing.T) {
	l := newUpgradeLab(t)
	l.queue(t, UpgradeOneAtATime)
	if kind := l.next(); kind != river.EventKindJobCompleted {
		t.Fatalf("job ended as %s", kind)
	}
	// Every node backed up before the control plane changes, which is upgraded before any worker
	for _, n := range []string{"cp-1", "worker-1", "worker-2"} {
		if l.at(n, StageBackup) > l.at("cp-1", StageUpgradeControlPlane) {
			t.Errorf("%s backed up after the control plane's upgrade began: %q", n, l.ran)
		}
	}
	if l.at("cp-1", StageKubelet) > min(l.at("worker-1", StageUpgradeNode), l.at("worker-2", StageUpgradeNode)) {
		t.Errorf("a worker started before the control plane was done: %q", l.ran)
	}
	// One worker at a time: whichever goes first is done before the other starts
	first, second := "worker-1", "worker-2"
	if l.at(second, StageUpgradeNode) < l.at(first, StageUpgradeNode) {
		first, second = second, first
	}
	if l.at(first, StageKubelet) > l.at(second, StageUpgradeNode) {
		t.Errorf("the workers overlapped: %q", l.ran)
	}
	r := l.latest(t)
	if r.Status != RunDone || r.From != "1.36.8" || r.To != "1.37.4" || r.Mode != UpgradeOneAtATime || len(l.ran) != 9 {
		t.Errorf("run = %+v, ran %q", r, l.ran)
	}
	// The cluster runs 1.37 now, which workers joining it follow, and every node is set up at it
	c, err := clusters.NewStore(l.pool).Get(t.Context(), l.cluster.ID)
	if err != nil || c.KubernetesVersion != "1.37" {
		t.Errorf("cluster = %+v, %v", c, err)
	}
	for _, n := range c.Nodes {
		if n.Status != nodes.StatusSetUp {
			t.Errorf("%s is %s", n.Name, n.Status)
		}
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestUpgradeAllAtOnce(t *testing.T) {
	l := newUpgradeLab(t)
	// Each worker's upgrade waits until the other's has begun too, which it never would one at a time
	both := make(chan struct{})
	var once sync.Once
	var started sync.WaitGroup
	started.Add(2)
	l.stage = func(n nodes.Node, stage string) error {
		if stage != StageUpgradeNode {
			return nil
		}
		started.Done()
		go func() { started.Wait(); once.Do(func() { close(both) }) }()
		select {
		case <-both:
			return nil
		case <-time.After(5 * time.Second):
			return errors.New("the other worker never began")
		}
	}
	l.queue(t, UpgradeAllAtOnce)
	if kind := l.next(); kind != river.EventKindJobCompleted {
		t.Fatalf("job ended as %s", kind)
	}
	if r := l.latest(t); r.Status != RunDone {
		t.Errorf("run = %+v, ran %q", r, l.ran)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestUpgradeStopsAtAFailedWorkerThenCarriesOn(t *testing.T) {
	l := newUpgradeLab(t)
	// Whichever worker goes first fails its kubelet; the other doesn't start
	var failing string
	l.stage = func(n nodes.Node, stage string) error {
		if stage == StageKubelet && n.Role == nodes.RoleWorker && (failing == "" || failing == n.Name) {
			failing = n.Name
			return errors.New("the drain gave up")
		}
		return nil
	}
	l.queue(t, UpgradeOneAtATime)
	if kind := l.next(); kind != river.EventKindJobCompleted {
		t.Fatalf("job ended as %s", kind)
	}
	other := map[string]string{"worker-1": "worker-2", "worker-2": "worker-1"}[failing]
	r := l.latest(t)
	if r.Status != RunFailed || r.Error != "The upgrade failed on "+failing+". Velrod stopped before upgrading "+other+"." {
		t.Fatalf("run = %+v", r)
	}
	stages := map[string]StageStatus{}
	for _, n := range r.Nodes {
		for _, st := range n.Stages {
			stages[nameOf(l.cluster, n.NodeID)+":"+st.ID] = st.Status
		}
	}
	// The other worker was backed up with the rest, and goes no further: its stages wait, rather than fail
	if stages[failing+":"+StageKubelet] != StageFailed || stages[other+":"+StageBackup] != StageDone ||
		stages[other+":"+StageUpgradeNode] != StagePending || stages[other+":"+StageKubelet] != StagePending {
		t.Errorf("stages = %v", stages)
	}

	// A worker that joined since isn't in it, so it doesn't carry on until that one goes
	u := &Upgrades{store: NewStore(l.pool, l.inserter)}
	late := joiningNode(t, l.pool, l.cluster, "worker-9")
	if _, err := u.Start(t.Context(), l.cluster.ID, UpgradeAllAtOnce); err == nil || err.Error() != "worker-9 was added to the cluster after the upgrade began" {
		t.Fatalf("with a node joined since: err = %v", err)
	}
	if _, err := l.pool.Exec(t.Context(), `DELETE FROM nodes WHERE id = $1`, late.ID); err != nil {
		t.Fatal(err)
	}

	// Started again, it carries on with what's left, to the same release, without a plan
	l.mu.Lock()
	l.ran, l.stage = nil, func(nodes.Node, string) error { return nil }
	l.mu.Unlock()
	bo := databasetest.Requester(t, l.pool, "Bo Peep")
	again, err := u.Start(actor.With(t.Context(), bo), l.cluster.ID, UpgradeAllAtOnce)
	if err != nil {
		t.Fatal(err)
	}
	if again.RequestedBy != bo {
		t.Errorf("the upgrade recorded %+v, want Bo", again.RequestedBy)
	}
	if kind := l.next(); kind != river.EventKindJobCompleted {
		t.Fatalf("job ended as %s", kind)
	}
	want := []string{failing + ":" + StageKubelet, other + ":" + StageUpgradeNode, other + ":" + StageKubelet}
	slices.Sort(l.ran)
	slices.Sort(want)
	if r := l.latest(t); r.ID != again.ID || r.Status != RunDone || r.To != "1.37.4" || r.Mode != UpgradeAllAtOnce || !slices.Equal(l.ran, want) {
		t.Errorf("again: %+v, ran %q", r, l.ran)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestUpgradeChangesNothingWithoutEveryBackup(t *testing.T) {
	l := newUpgradeLab(t)
	l.stage = func(n nodes.Node, stage string) error {
		if n.Name == "worker-2" && stage == StageBackup {
			return errors.New("no room for the backup")
		}
		return nil
	}
	l.queue(t, UpgradeOneAtATime)
	if kind := l.next(); kind != river.EventKindJobCompleted {
		t.Fatalf("job ended as %s", kind)
	}
	for _, s := range l.ran {
		if !strings.HasSuffix(s, ":"+StageBackup) {
			t.Errorf("ran %s without every backup", s)
		}
	}
	if r := l.latest(t); r.Status != RunFailed || r.Error != "The upgrade failed on worker-2. Velrod stopped before upgrading cp-1 and worker-1." {
		t.Errorf("run = %+v", r)
	}
	// Nothing upgraded, so the cluster's version stays
	if c, err := clusters.NewStore(l.pool).Get(t.Context(), l.cluster.ID); err != nil || c.KubernetesVersion != "1.36" {
		t.Errorf("cluster = %+v, %v", c, err)
	}
}

func nameOf(c clusters.Cluster, id uuid.UUID) string {
	for _, n := range c.Nodes {
		if n.ID == id {
			return n.Name
		}
	}
	return ""
}

// upgraded records a finished upgrade of the cluster from one release to another, after any recorded before it.
func upgraded(t *testing.T, pool *pgxpool.Pool, clusterID uuid.UUID, from, to string) uuid.UUID {
	t.Helper()
	ctx := t.Context()
	time.Sleep(2 * time.Millisecond)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var id uuid.UUID
	if err := tx.QueryRow(ctx, `INSERT INTO setup_runs (cluster_id, kind, from_release, to_release, mode, status)
		VALUES ($1, 'upgrade', $2, $3, 'one-at-a-time', 'done') RETURNING id`, clusterID, from, to).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if err := insertStages(ctx, tx, id, clusterID, upgradeStages); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE setup_stages SET status = 'done' WHERE run_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return id
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestStartUpgradeRollback(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := createCluster(t, pool, "prod", 2)
	setUpCluster(t, pool, c)
	u := &Upgrades{store: NewStore(pool, inserter), clusters: clusters.NewStore(pool)}
	if _, err := u.StartRollback(ctx, c.ID); !errors.Is(err, ErrNoRun) {
		t.Fatalf("never upgraded: err = %v", err)
	}
	first := upgraded(t, pool, c.ID, "1.37.3", "1.37.4")

	// A worker joined since, which the backup doesn't know
	late := joiningNode(t, pool, c, "worker-9")
	if _, err := u.StartRollback(ctx, c.ID); err == nil || err.Error() != "worker-9 was added to the cluster after the upgrade began" {
		t.Fatalf("with a node joined since: err = %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM nodes WHERE id = $1`, late.ID); err != nil {
		t.Fatal(err)
	}
	// A deploy under way would be undone, or cut off part way
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`WITH p AS (INSERT INTO projects (name) VALUES ('Shop') RETURNING id),
			e AS (INSERT INTO environments (project_id, name, cluster_id, namespace) SELECT id, 'production', $1, 'shop' FROM p RETURNING id),
			s AS (INSERT INTO services (project_id, name, hostname) SELECT id, 'API', 'api' FROM p RETURNING id)
		INSERT INTO releases (service_id, environment_id, number, status, settings) SELECT s.id, e.id, 1, 'deploying', '{}' FROM s, e`, c.ID)
	if _, err := u.StartRollback(ctx, c.ID); !errors.Is(err, scope.ErrDeploying) {
		t.Errorf("beside a deploy: err = %v", err)
	}
	exec(`UPDATE setup_runs SET status = 'failed' WHERE id = $1`, first)
	if _, err := u.Start(ctx, c.ID, UpgradeOneAtATime); !errors.Is(err, scope.ErrDeploying) {
		t.Errorf("an upgrade carried on beside a deploy: err = %v", err)
	}
	exec(`UPDATE setup_runs SET status = 'done' WHERE id = $1`, first)
	exec(`UPDATE releases SET status = 'live'`)
	r, err := u.StartRollback(ctx, c.ID)
	if err != nil || r.Step != rollback.StepUpgrade || r.NodeID != nil {
		t.Fatalf("rollback = %+v, %v", r, err)
	}
	if _, err := u.StartRollback(ctx, c.ID); !errors.Is(err, scope.ErrRollingBack) {
		t.Errorf("a second one: err = %v", err)
	}

	// It failed part way: the upgrade can't carry on, since nodes may be at either release, and the plan says so
	if _, err := pool.Exec(ctx, `UPDATE rollbacks SET status = 'failed' WHERE id = $1`, r.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := u.Start(ctx, c.ID, UpgradeOneAtATime); !errors.Is(err, ErrRollbackUnfinished) {
		t.Errorf("an upgrade after the rollback failed: err = %v", err)
	}
	if p, err := u.Plan(ctx, c.ID); err != nil || len(p.Problems) != 1 || !strings.HasPrefix(p.Problems[0], "Rolling the upgrade back failed part way.") {
		t.Errorf("plan = %+v, %v", p, err)
	}

	// A later upgrade, rolled back, took the first's backup with it
	second := upgraded(t, pool, c.ID, "1.37.4", "1.37.5")
	time.Sleep(2 * time.Millisecond)
	if _, err := pool.Exec(ctx, `INSERT INTO rollbacks (cluster_id, step, status) VALUES ($1, 'upgrade', 'done')`, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM setup_runs WHERE id = $1`, second); err != nil {
		t.Fatal(err)
	}
	if _, err := u.StartRollback(ctx, c.ID); !errors.Is(err, ErrBackupGone) {
		t.Errorf("after a later upgrade was rolled back: err = %v (the first is %s)", err, first)
	}
	if r, err := u.Latest(ctx, c.ID); err != nil || r.ID != first || r.BackupKept {
		t.Errorf("latest = %+v, %v", r, err)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestRollbackOfAnUpgradeRemovedSinceFinishes(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := createCluster(t, pool, "prod", 1)
	setUpCluster(t, pool, c)
	key := newSigner(t).PublicKey()
	for _, n := range c.Nodes {
		if err := nodes.RecordHostKey(ctx, pool, n.ID, key); err != nil {
			t.Fatal(err)
		}
	}
	first := upgraded(t, pool, c.ID, "1.37.3", "1.37.4")
	second := upgraded(t, pool, c.ID, "1.37.4", "1.37.5")
	u := &Upgrades{store: NewStore(pool, inserter)}
	r, err := u.StartRollback(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	// A try before restored the nodes and removed the second upgrade, then stopped before recording the rollback
	if _, err := pool.Exec(ctx, `DELETE FROM setup_runs WHERE id = $1`, second); err != nil {
		t.Fatal(err)
	}
	signer := newSigner(t)
	rw := NewRollbackWorker(NewStore(pool, nil), clusters.NewStore(pool), signerFunc(func() (ssh.Signer, error) { return signer, nil }))
	rw.dial = func(_ context.Context, target remote.Target, _ ssh.Signer, _ ssh.PublicKey) (session, error) {
		t.Errorf("logged in to %s", target.Address)
		return nil, errors.New("no node to log in to")
	}
	next := work(t, pool, func(workers *river.Workers) { river.AddWorker(workers, rw) })
	if kind := next(); kind != river.EventKindJobCompleted {
		t.Fatalf("rollback ended as %s", kind)
	}
	// It finishes, leaving the first upgrade as it was, rather than restore that from a backup it no longer has
	if latest, err := rollback.NewStore(pool).Latest(ctx, c.ID); err != nil || latest.ID != r.ID || latest.Status != rollback.Done {
		t.Errorf("rollback = %+v, %v", latest, err)
	}
	if latest, err := u.Latest(ctx, c.ID); err != nil || latest.ID != first || latest.Status != RunDone {
		t.Errorf("latest upgrade = %+v, %v", latest, err)
	}
}

// dropArgs is a job that does what a rollback does once it restored an upgrade's backup, or had none to restore
type dropArgs struct{ Restored bool }

func (dropArgs) Kind() string { return "drop" }

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestRestoringPutsServicesBack(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := createCluster(t, pool, "prod", 1)
	store := NewStore(pool, nil)
	next := work(t, pool, func(workers *river.Workers) {
		// River queues only what one of its workers can do
		river.AddWorker(workers, river.WorkFunc(func(context.Context, *river.Job[services.PutBackArgs]) error { return nil }))
		river.AddWorker(workers, river.WorkFunc(func(ctx context.Context, job *river.Job[dropArgs]) error {
			up, err := store.latestUpgrade(ctx, c.ID)
			if err != nil {
				return err
			}
			return store.dropUpgrade(ctx, up, job.Args.Restored)
		}))
	})
	drop := func(restored bool) (args []services.PutBackArgs) {
		t.Helper()
		if _, err := inserter.Insert(ctx, dropArgs{restored}, nil); err != nil {
			t.Fatal(err)
		}
		if kind := next(); kind != river.EventKindJobCompleted {
			t.Fatalf("it ended as %s", kind)
		}
		if _, err := store.latestUpgrade(ctx, c.ID); !errors.Is(err, ErrNoRun) {
			t.Errorf("the upgrade is still there: %v", err)
		}
		rows, _ := pool.Query(ctx, `SELECT args FROM river.river_job WHERE kind = $1`, services.PutBackArgs{}.Kind())
		args, err := pgx.CollectRows(rows, pgx.RowTo[services.PutBackArgs])
		if err != nil {
			t.Fatal(err)
		}
		return args
	}

	upgraded(t, pool, c.ID, "1.37.3", "1.37.4")
	if args := drop(false); len(args) != 0 {
		t.Errorf("with nothing restored, it puts back %+v", args)
	}
	// Carried on, its backup is from an earlier run of it
	id := upgraded(t, pool, c.ID, "1.37.3", "1.37.4")
	backup := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	if _, err := pool.Exec(ctx, `UPDATE setup_stages SET started_at = $2 WHERE run_id = $1 AND stage = 'backup'`, id, backup); err != nil {
		t.Fatal(err)
	}
	if args := drop(true); len(args) != 1 || args[0].ClusterID != c.ID || !args[0].Since.Equal(backup) {
		t.Errorf("it puts back %+v, want what changed since %v", args, backup)
	}
}

func TestBackupOfIsTheLast(t *testing.T) {
	// A backup that failed and ran again recorded a second, which replaced the first
	changes := []Change{{Kind: ChangeBackup, Path: backupsDir + "/aaaaaaaa"}, {Kind: ChangeFile, Path: "/x"}, {Kind: ChangeBackup, Path: backupsDir + "/bbbbbbbb"}}
	if got := backupOf(changes); got != backupsDir+"/bbbbbbbb" {
		t.Errorf("backupOf = %q", got)
	}
}
