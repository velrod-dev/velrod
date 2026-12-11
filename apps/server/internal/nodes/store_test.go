package nodes

import (
	"errors"
	"fmt"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

// newCluster stores a cluster with its control plane node, in one transaction as the database requires.
func newCluster(t *testing.T, pool *pgxpool.Pool, name string) uuid.UUID {
	t.Helper()
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var id uuid.UUID
	err = tx.QueryRow(ctx,
		`INSERT INTO clusters (name, kubernetes_version, container_runtime, cni, pod_network_cidr, service_cidr, dns_domain)
		 VALUES ($1, '1.37', 'containerd', 'flannel', '10.244.0.0/16', '10.96.0.0/12', 'cluster.local') RETURNING id`, name).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	cp := New{ClusterID: id, Role: RoleControlPlane, Name: "cp", Address: name + "-cp.example.com", SSHPort: 22, SSHUser: "root"}
	if _, err := Insert(ctx, tx, cp); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return id
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestStoreAddWorkerAndList(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	ctx := t.Context()
	prod := newCluster(t, pool, "prod")
	staging := newCluster(t, pool, "staging")

	first, err := store.AddWorker(ctx, New{ClusterID: prod, Name: "worker-1", Address: "Node1.Example.com", SSHPort: 22,
		SSHUser: "root", InternalIP: "192.168.1.11"})
	if err != nil {
		t.Fatal(err)
	}
	if first.Address != "node1.example.com" || first.ID.Version() != 7 || first.CreatedAt.IsZero() ||
		first.Role != RoleWorker || first.ClusterName != "prod" || first.InternalIP != netip.MustParseAddr("192.168.1.11") {
		t.Fatalf("stored %+v, want a normalized worker of prod with its internal IP", first)
	}
	// AddWorker always adds a worker, whatever role the caller asked for
	if w, err := store.AddWorker(ctx, New{ClusterID: staging, Role: RoleControlPlane, Name: "worker-1", Address: "10.0.0.2",
		SSHPort: 2222, SSHUser: "admin"}); err != nil || w.Role != RoleWorker {
		t.Fatalf("AddWorker = %+v, %v; want a worker", w, err)
	}

	list, err := store.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, n := range list {
		got = append(got, n.ClusterName+"/"+n.Name+"/"+string(n.Role))
	}
	want := []string{"prod/cp/control-plane", "prod/worker-1/worker", "staging/cp/control-plane", "staging/worker-1/worker"}
	if len(got) != len(want) {
		t.Fatalf("list = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("list = %v, want %v", got, want)
		}
	}
	if list[3].SSHPort != 2222 || list[3].InternalIP.IsValid() {
		t.Fatalf("staging worker = %+v, want port 2222 and no internal IP", list[3])
	}
}

func TestStoreRejectsDuplicates(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	ctx := t.Context()
	prod := newCluster(t, pool, "prod")
	staging := newCluster(t, pool, "staging")
	if _, err := store.AddWorker(ctx, New{ClusterID: prod, Name: "worker-1", Address: "node1.example.com", SSHPort: 22, SSHUser: "root"}); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		n    New
		want error
	}{
		{"same name in the same cluster", New{ClusterID: prod, Name: "worker-1", Address: "10.0.0.9", SSHPort: 22, SSHUser: "root"}, ErrNameTaken},
		// A server can't be in two clusters, and a different spelling of its host is still the same server
		{"same address and port in another cluster", New{ClusterID: staging, Name: "worker-2", Address: "NODE1.example.com.", SSHPort: 22, SSHUser: "root"}, ErrAddressTaken},
		{"unknown cluster", New{ClusterID: uuid.New(), Name: "worker-3", Address: "10.0.0.3", SSHPort: 22, SSHUser: "root"}, ErrClusterNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := store.AddWorker(ctx, tt.n); !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
		})
	}

	// Names are unique per cluster, and the same host on another port is a different SSH endpoint
	if _, err := store.AddWorker(ctx, New{ClusterID: staging, Name: "worker-1", Address: "node1.example.com", SSHPort: 2222, SSHUser: "root"}); err != nil {
		t.Fatalf("same name in another cluster, same host on another port: %v", err)
	}
}

func TestStoreValidatesBeforeTouchingTheDatabase(t *testing.T) {
	// A nil pool would panic if AddWorker reached the database
	_, err := NewStore(nil).AddWorker(t.Context(), New{Name: "worker-1", Address: "bad address", SSHPort: 22, SSHUser: "root"})
	if _, ok := errors.AsType[*validation.Error](err); !ok {
		t.Fatalf("err = %v, want a *validation.Error", err)
	}
}

func TestDatabaseKeepsAControlPlaneInEveryCluster(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	prod := newCluster(t, pool, "prod")
	wantViolation := func(t *testing.T, err error) {
		t.Helper()
		pgErr, ok := errors.AsType[*pgconn.PgError](err)
		if !ok || pgErr.ConstraintName != "clusters_control_plane_check" {
			t.Fatalf("err = %v, want a clusters_control_plane_check violation", err)
		}
	}

	t.Run("a cluster without nodes", func(t *testing.T) {
		_, err := pool.Exec(ctx, `INSERT INTO clusters (name, kubernetes_version, container_runtime, cni, pod_network_cidr,
			service_cidr, dns_domain) VALUES ('empty', '1.37', 'containerd', 'flannel', '10.244.0.0/16', '10.96.0.0/12', 'cluster.local')`)
		wantViolation(t, err)
	})
	t.Run("removing the only control plane", func(t *testing.T) {
		_, err := pool.Exec(ctx, `DELETE FROM nodes WHERE cluster_id = $1 AND role = 'control-plane'`, prod)
		wantViolation(t, err)
	})
	t.Run("demoting the only control plane", func(t *testing.T) {
		_, err := pool.Exec(ctx, `UPDATE nodes SET role = 'worker' WHERE cluster_id = $1`, prod)
		wantViolation(t, err)
	})
	t.Run("deleting the cluster takes its nodes", func(t *testing.T) {
		if _, err := pool.Exec(ctx, `DELETE FROM clusters WHERE id = $1`, prod); err != nil {
			t.Fatal(err)
		}
		var left int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM nodes WHERE cluster_id = $1`, prod).Scan(&left); err != nil || left != 0 {
			t.Fatalf("%d nodes left (err %v), want 0", left, err)
		}
	})
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestHostKeys(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	prod := newCluster(t, pool, "prod")
	other := newCluster(t, pool, "other")
	worker, err := NewStore(pool).AddWorker(ctx, New{ClusterID: prod, Name: "w", Address: "10.0.0.2", SSHPort: 22, SSHUser: "root"})
	if err != nil {
		t.Fatal(err)
	}

	keys, err := HostKeys(ctx, pool, prod)
	if err != nil || len(keys) != 0 {
		t.Fatalf("HostKeys before any login = %v, %v; want none", keys, err)
	}

	first, second := hostKey(t, "AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"),
		hostKey(t, "AAAAC3NzaC1lZDI1NTE5AAAAILYMx5ThlBUbQ9Tl5fb9lCnZ1Ep3Ov8xg0Nfvj/kSMDg")
	if err := RecordHostKey(ctx, pool, worker.ID, first); err != nil {
		t.Fatal(err)
	}
	// Only the first key a node presents is kept
	if err := RecordHostKey(ctx, pool, worker.ID, second); err != nil {
		t.Fatal(err)
	}

	keys, err = HostKeys(ctx, pool, prod)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || keys[worker.ID] == nil || string(keys[worker.ID].Marshal()) != string(first.Marshal()) {
		t.Fatalf("HostKeys = %v, want only the worker's first key", keys)
	}
	if keys, _ := HostKeys(ctx, pool, other); len(keys) != 0 {
		t.Errorf("another cluster's keys = %v, want none", keys)
	}
}

func hostKey(t *testing.T, base64 string) ssh.PublicKey {
	t.Helper()
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte("ssh-ed25519 " + base64))
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestStoreInCluster(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	ctx := t.Context()
	prod := newCluster(t, pool, "prod")
	newCluster(t, pool, "other")
	if _, err := store.AddWorker(ctx, New{ClusterID: prod, Name: "w", Address: "10.0.0.2", SSHPort: 22, SSHUser: "root"}); err != nil {
		t.Fatal(err)
	}

	list, err := store.InCluster(ctx, prod)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Name != "cp" || list[1].Name != "w" || list[1].ClusterName != "prod" {
		t.Fatalf("InCluster = %+v, want cp then w, both of prod", list)
	}

	if n, err := store.Get(ctx, list[1].ID); err != nil || n.Name != "w" || n.ClusterName != "prod" || n.Status != StatusNotChecked {
		t.Errorf("Get(w) = %+v, %v", n, err)
	}
	if _, err := store.Get(ctx, uuid.New()); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get of an unknown node: err = %v, want ErrNotFound", err)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestStoreAddsWorkersBeforeOrAfterSetup(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	ctx := t.Context()
	prod := newCluster(t, pool, "prod")
	exec := func(query string, args ...any) {
		t.Helper()
		// A moment apart, so each row is newer than the last
		time.Sleep(2 * time.Millisecond)
		if _, err := pool.Exec(ctx, query, append([]any{prod}, args...)...); err != nil {
			t.Fatal(err)
		}
	}
	add := func(name string) (Node, error) {
		return store.AddWorker(ctx, New{ClusterID: prod, Name: name, Address: name + ".example.com", SSHPort: 22, SSHUser: "root"})
	}

	// While the cluster's setup waits, runs or has failed, a worker would be part of neither it nor a cluster that's set up
	exec(`INSERT INTO setup_runs (cluster_id) VALUES ($1)`)
	if _, err := add("w1"); !errors.Is(err, ErrSetupUnfinished) {
		t.Errorf("during a setup: err = %v, want ErrSetupUnfinished", err)
	}
	exec(`UPDATE setup_runs SET status = 'failed' WHERE cluster_id = $1`)
	if _, err := add("w1"); !errors.Is(err, ErrSetupUnfinished) {
		t.Errorf("after a failed setup: err = %v, want ErrSetupUnfinished", err)
	}
	// Once set up, workers join it on their own, even while another one is rolled back
	exec(`UPDATE setup_runs SET status = 'done' WHERE cluster_id = $1`)
	w1, err := add("w1")
	if err != nil {
		t.Fatalf("once set up: err = %v", err)
	}
	exec(`INSERT INTO rollbacks (cluster_id, node_id, step) VALUES ($1, $2, 'setup')`, w1.ID)
	if _, err := add("w2"); err != nil {
		t.Errorf("while another worker is rolled back: err = %v", err)
	}
	// An upgrade covers the nodes it started with, and once it's over, workers join the upgraded cluster
	exec(`INSERT INTO setup_runs (cluster_id, kind, from_release, to_release, mode) VALUES ($1, 'upgrade', '1.37.3', '1.37.4', 'all-at-once')`)
	if _, err := add("w9"); !errors.Is(err, scope.ErrUpgrading) {
		t.Errorf("during an upgrade: err = %v, want scope.ErrUpgrading", err)
	}
	exec(`UPDATE setup_runs SET status = 'failed' WHERE cluster_id = $1 AND kind = 'upgrade'`)
	if _, err := add("w9"); err != nil {
		t.Errorf("after an upgrade failed: err = %v", err)
	}
	exec(`UPDATE rollbacks SET status = 'done' WHERE cluster_id = $1`)
	exec(`INSERT INTO rollbacks (cluster_id, step) VALUES ($1, 'setup')`)
	if _, err := add("w3"); !errors.Is(err, scope.ErrRollingBack) {
		t.Errorf("during the cluster's rollback: err = %v, want scope.ErrRollingBack", err)
	}
	exec(`UPDATE rollbacks SET status = 'failed' WHERE cluster_id = $1 AND status = 'queued'`)
	if _, err := add("w3"); !errors.Is(err, ErrSetupUnfinished) {
		t.Errorf("after the cluster's rollback failed part way: err = %v, want ErrSetupUnfinished", err)
	}
	// Rolled back, the setup is gone, and workers are set up with the cluster again
	exec(`INSERT INTO rollbacks (cluster_id, step, status) VALUES ($1, 'setup', 'done')`)
	exec(`DELETE FROM setup_runs WHERE cluster_id = $1`)
	if _, err := add("w3"); err != nil {
		t.Errorf("after the rollback: err = %v", err)
	}
	if _, err := store.AddWorker(ctx, New{ClusterID: uuid.New(), Name: "w4", Address: "10.0.0.9", SSHPort: 22, SSHUser: "root"}); !errors.Is(err, ErrClusterNotFound) {
		t.Errorf("unknown cluster: err = %v, want ErrClusterNotFound", err)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestStoreSeesASetupStartedWhileItWaits(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	prod := newCluster(t, pool, "prod")

	// A setup starts, holding the cluster as it records its stages
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT 1 FROM clusters WHERE id = $1 FOR UPDATE`, prod); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO setup_runs (cluster_id) VALUES ($1)`, prod); err != nil {
		t.Fatal(err)
	}
	// A worker added meanwhile waits for the cluster, then sees the setup
	added := make(chan error, 1)
	go func() {
		_, err := NewStore(pool).AddWorker(ctx, New{ClusterID: prod, Name: "w1", Address: "w1.example.com", SSHPort: 22, SSHUser: "root"})
		added <- err
	}()
	time.Sleep(300 * time.Millisecond)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-added; !errors.Is(err, ErrSetupUnfinished) {
		t.Errorf("err = %v, want ErrSetupUnfinished", err)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestStoreTakesAConnectedClusterAsSetUp(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	ctx := t.Context()
	prod := newCluster(t, pool, "prod")
	if _, err := pool.Exec(ctx, `UPDATE nodes SET connected = true WHERE cluster_id = $1`, prod); err != nil {
		t.Fatal(err)
	}

	// The nodes it came with are set up; a worker added joins it on its own, once checked
	if _, err := store.AddWorker(ctx, New{ClusterID: prod, Name: "w1", Address: "w1.example.com", SSHPort: 22, SSHUser: "root"}); err != nil {
		t.Fatalf("adding a worker: %v", err)
	}
	got, err := store.InCluster(ctx, prod)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Status{"cp": StatusSetUp, "w1": StatusNotChecked}
	if len(got) != len(want) {
		t.Fatalf("got %d nodes, want %d", len(got), len(want))
	}
	for _, n := range got {
		if n.Status != want[n.Name] {
			t.Errorf("%s is %s, want %s", n.Name, n.Status, want[n.Name])
		}
		// Only the node it came with
		if n.Connected != (n.Name == "cp") {
			t.Errorf("%s: Connected = %v", n.Name, n.Connected)
		}
	}

	// A rollback of the whole cluster leaves the node it came with as it is; one of its own, taking it out, says how it goes
	cp := got[0]
	statusOf := func(t *testing.T) Status {
		t.Helper()
		n, err := store.Get(ctx, cp.ID)
		if err != nil {
			t.Fatal(err)
		}
		return n.Status
	}
	if _, err := pool.Exec(ctx, `INSERT INTO rollbacks (cluster_id, step, status) VALUES ($1, 'setup', 'failed')`, prod); err != nil {
		t.Fatal(err)
	}
	if s := statusOf(t); s != StatusSetUp {
		t.Errorf("after its cluster's rollback failed: %s, want set up", s)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO rollbacks (cluster_id, node_id, step, status, then_delete) VALUES ($1, $2, 'setup', 'running', true)`, prod, cp.ID); err != nil {
		t.Fatal(err)
	}
	if s := statusOf(t); s != StatusRollingBack {
		t.Errorf("while it's taken out of the cluster: %s, want rolling back", s)
	}
}

func TestStoreReadsEachNodesStatus(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	ctx := t.Context()
	prod := newCluster(t, pool, "prod")
	other := newCluster(t, pool, "other")
	worker := func(name string) Node {
		t.Helper()
		w, err := store.AddWorker(ctx, New{ClusterID: prod, Name: name, Address: name + ".example.com", SSHPort: 22, SSHUser: "root"})
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	w1 := worker("w1")
	if w1.Status != StatusNotChecked {
		t.Errorf("a worker just added: status = %s, want %s", w1.Status, StatusNotChecked)
	}
	var cp uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM nodes WHERE cluster_id = $1 AND role = 'control-plane'`, prod).Scan(&cp); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	// A run with a passed result for each node given, and a failed one for each node in failed
	checkRun := func(passed []uuid.UUID, failed ...uuid.UUID) {
		t.Helper()
		var run uuid.UUID
		if err := pool.QueryRow(ctx, `INSERT INTO precheck_runs (cluster_id, status) VALUES ($1, 'done') RETURNING id`, prod).Scan(&run); err != nil {
			t.Fatal(err)
		}
		for _, id := range passed {
			exec(`INSERT INTO precheck_results (run_id, node_id, position, check_id, title, status, message) VALUES ($1, $2, 0, 'memory', 'Memory', 'passed', '4 GB.')`, run, id)
		}
		for _, id := range failed {
			exec(`INSERT INTO precheck_results (run_id, node_id, position, check_id, title, status, message) VALUES ($1, $2, 1, 'swap', 'Swap', 'failed', 'Swap is on.')`, run, id)
		}
	}
	// Each node of prod by name, from both ways of listing them, which must agree; other's control plane never changes
	want := func(step string, statuses map[string]Status) {
		t.Helper()
		all, err := store.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		in, err := store.InCluster(ctx, prod)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]Status{}
		for _, n := range all {
			if n.ClusterID == other {
				if n.Status != StatusNotChecked {
					t.Errorf("%s: other cluster's %s is %s, want %s", step, n.Name, n.Status, StatusNotChecked)
				}
				continue
			}
			got[n.Name] = n.Status
		}
		for _, n := range in {
			if got[n.Name] != n.Status {
				t.Errorf("%s: %s is %s in the list but %s in its cluster", step, n.Name, got[n.Name], n.Status)
			}
		}
		for name, status := range statuses {
			if got[name] != status {
				t.Errorf("%s: %s is %s, want %s", step, name, got[name], status)
			}
		}
	}

	want("before any check", map[string]Status{"cp": StatusNotChecked, "w1": StatusNotChecked})
	exec(`INSERT INTO precheck_runs (cluster_id) VALUES ($1)`, prod)
	want("check waiting", map[string]Status{"cp": StatusChecking, "w1": StatusChecking})
	exec(`UPDATE precheck_runs SET status = 'failed' WHERE cluster_id = $1`, prod)
	want("check couldn't run", map[string]Status{"cp": StatusChecksFailed, "w1": StatusChecksFailed})
	checkRun([]uuid.UUID{cp, w1.ID}, w1.ID)
	want("w1 has a failure", map[string]Status{"cp": StatusChecked, "w1": StatusChecksFailed})
	w2 := worker("w2")
	want("w2 added after the check", map[string]Status{"cp": StatusChecked, "w1": StatusChecksFailed, "w2": StatusNotChecked})
	checkRun([]uuid.UUID{cp, w1.ID, w2.ID})
	want("all passed", map[string]Status{"cp": StatusChecked, "w1": StatusChecked, "w2": StatusChecked})

	var setup uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO setup_runs (cluster_id) VALUES ($1) RETURNING id`, prod).Scan(&setup); err != nil {
		t.Fatal(err)
	}
	for i, stage := range []string{"packages", "control-plane", "pod-network"} {
		exec(`INSERT INTO setup_stages (run_id, node_id, stage, position) VALUES ($1, $2, $3, $4)`, setup, cp, stage, i)
	}
	for _, id := range []uuid.UUID{w1.ID, w2.ID} {
		exec(`INSERT INTO setup_stages (run_id, node_id, stage, position) VALUES ($1, $2, 'packages', 0), ($1, $2, 'join', 1)`, setup, id)
	}
	want("setup waiting", map[string]Status{"cp": StatusSettingUp, "w1": StatusSettingUp, "w2": StatusSettingUp})
	exec(`UPDATE setup_runs SET status = 'running' WHERE id = $1`, setup)
	exec(`UPDATE setup_stages SET status = 'done' WHERE run_id = $1 AND node_id = $2`, setup, cp)
	exec(`UPDATE setup_stages SET status = 'failed' WHERE run_id = $1 AND node_id = $2 AND stage = 'packages'`, setup, w1.ID)
	want("setup part way", map[string]Status{"cp": StatusSetUp, "w1": StatusSetupFailed, "w2": StatusSettingUp})
	exec(`UPDATE setup_runs SET status = 'failed' WHERE id = $1`, setup)
	want("setup failed", map[string]Status{"cp": StatusSetUp, "w1": StatusSetupFailed, "w2": StatusSetupFailed})

	exec(`INSERT INTO rollbacks (cluster_id, step) VALUES ($1, 'setup')`, prod)
	want("setup rolling back", map[string]Status{"cp": StatusRollingBack, "w1": StatusRollingBack, "w2": StatusRollingBack})
	exec(`UPDATE rollbacks SET status = 'failed' WHERE cluster_id = $1`, prod)
	want("setup rollback failed", map[string]Status{"cp": StatusRollbackFailed, "w1": StatusRollbackFailed, "w2": StatusRollbackFailed})
	// A done rollback removes the setup, and the checks it rested on show again
	exec(`INSERT INTO rollbacks (cluster_id, step, status) VALUES ($1, 'setup', 'done')`, prod)
	exec(`DELETE FROM setup_runs WHERE cluster_id = $1`, prod)
	want("setup rolled back", map[string]Status{"cp": StatusChecked, "w1": StatusChecked, "w2": StatusChecked})
	exec(`INSERT INTO rollbacks (cluster_id, step, status) VALUES ($1, 'checks', 'failed')`, prod)
	want("checks rollback failed", map[string]Status{"cp": StatusRollbackFailed, "w1": StatusRollbackFailed, "w2": StatusRollbackFailed})
	exec(`INSERT INTO rollbacks (cluster_id, step, status) VALUES ($1, 'checks', 'done')`, prod)
	exec(`DELETE FROM precheck_runs WHERE cluster_id = $1`, prod)
	want("checks rolled back", map[string]Status{"cp": StatusNotChecked, "w1": StatusNotChecked, "w2": StatusNotChecked})
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestDatabaseScopesRunsToNodes(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	ctx := t.Context()
	prod := newCluster(t, pool, "prod")
	other := newCluster(t, pool, "other")
	add := func(cluster uuid.UUID, name string) uuid.UUID {
		t.Helper()
		n, err := store.AddWorker(ctx, New{ClusterID: cluster, Name: name, Address: name + ".example.com", SSHPort: 22, SSHUser: "root"})
		if err != nil {
			t.Fatal(err)
		}
		return n.ID
	}
	w1, w2, stranger := add(prod, "w1"), add(prod, "w2"), add(other, "w9")
	constraint := func(err error) string {
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
			return pgErr.ConstraintName
		}
		return fmt.Sprint(err)
	}

	for _, table := range []string{"precheck_runs", "setup_runs", "rollbacks"} {
		insert := func(cluster uuid.UUID, node *uuid.UUID) error {
			query := `INSERT INTO ` + table + ` (cluster_id, node_id) VALUES ($1, $2)`
			if table == "rollbacks" {
				query = `INSERT INTO rollbacks (cluster_id, node_id, step) VALUES ($1, $2, 'setup')`
			}
			_, err := pool.Exec(ctx, query, cluster, node)
			return err
		}
		if err := insert(prod, &stranger); constraint(err) != table+"_node_id_fkey" {
			t.Errorf("%s: a run naming another cluster's node: err = %v, want %s_node_id_fkey", table, err, table)
		}
		// The cluster's own run and each node's wait side by side, but a node has one at a time
		for _, node := range []*uuid.UUID{nil, &w1, &w2} {
			if err := insert(prod, node); err != nil {
				t.Errorf("%s: first active run of %v: %v", table, node, err)
			}
		}
		if err := insert(prod, &w1); constraint(err) != table+"_one_active_per_node" {
			t.Errorf("%s: a second active run of w1: err = %v, want %s_one_active_per_node", table, err, table)
		}
		if err := insert(prod, nil); constraint(err) != table+"_one_active" {
			t.Errorf("%s: a second active run of the cluster: err = %v, want %s_one_active", table, err, table)
		}
		if _, err := pool.Exec(ctx, `UPDATE `+table+` SET status = 'done' WHERE cluster_id = $1`, prod); err != nil {
			t.Fatal(err)
		}
	}

	// Each node's status reads its own runs and the cluster's, never another node's
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`DELETE FROM rollbacks WHERE cluster_id = $1`, prod)
	exec(`DELETE FROM setup_runs WHERE cluster_id = $1`, prod)
	exec(`DELETE FROM precheck_runs WHERE cluster_id = $1`, prod)
	exec(`INSERT INTO precheck_runs (cluster_id, status) VALUES ($1, 'done')`, prod)
	exec(`INSERT INTO precheck_results (run_id, node_id, position, check_id, title, status, message)
		SELECT r.id, n.id, 0, 'memory', 'Memory', 'passed', '4 GB.' FROM precheck_runs r, nodes n WHERE r.cluster_id = $1 AND n.cluster_id = $1`, prod)
	exec(`INSERT INTO precheck_runs (cluster_id, node_id) VALUES ($1, $2)`, prod, w2)
	statuses := func() map[string]Status {
		t.Helper()
		list, err := store.InCluster(ctx, prod)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]Status{}
		for _, n := range list {
			got[n.Name] = n.Status
		}
		return got
	}
	if got := statuses(); got["cp"] != StatusChecked || got["w1"] != StatusChecked || got["w2"] != StatusChecking {
		t.Errorf("w2 checked again on its own: statuses = %v, want only w2 checking", got)
	}
	exec(`INSERT INTO rollbacks (cluster_id, node_id, step) VALUES ($1, $2, 'checks')`, prod, w1)
	if got := statuses(); got["cp"] != StatusChecked || got["w1"] != StatusRollingBack || got["w2"] != StatusChecking {
		t.Errorf("w1 rolling back on its own: statuses = %v, want cp checked, w1 rolling back, w2 checking", got)
	}

	// A node's runs go with it
	exec(`DELETE FROM nodes WHERE id = $1`, w1)
	var left int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM precheck_runs WHERE node_id = $1) + (SELECT count(*) FROM setup_runs WHERE node_id = $1)
		+ (SELECT count(*) FROM rollbacks WHERE node_id = $1)`, w1).Scan(&left); err != nil || left != 0 {
		t.Errorf("runs of a deleted node: %d left, err %v", left, err)
	}
}
