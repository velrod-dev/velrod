package nodes

import (
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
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
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestStoreAddsWorkersBeforeSetup(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	ctx := t.Context()
	prod := newCluster(t, pool, "prod")
	exec := func(query string) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, prod); err != nil {
			t.Fatal(err)
		}
	}
	worker := func(name string) New {
		return New{ClusterID: prod, Name: name, Address: name + ".example.com", SSHPort: 22, SSHUser: "root"}
	}

	// A setup's own stages hold the nodes it sets up, so one added now, or after, would never be
	exec(`INSERT INTO setup_runs (cluster_id) VALUES ($1)`)
	if _, err := store.AddWorker(ctx, worker("w1")); !errors.Is(err, ErrSetUp) {
		t.Errorf("during a setup: err = %v, want ErrSetUp", err)
	}
	exec(`UPDATE setup_runs SET status = 'done' WHERE cluster_id = $1`)
	if _, err := store.AddWorker(ctx, worker("w1")); !errors.Is(err, ErrSetUp) {
		t.Errorf("once set up: err = %v, want ErrSetUp", err)
	}
	exec(`INSERT INTO rollbacks (cluster_id, step) VALUES ($1, 'setup')`)
	if _, err := store.AddWorker(ctx, worker("w1")); !errors.Is(err, ErrRollingBack) {
		t.Errorf("during a rollback: err = %v, want ErrRollingBack", err)
	}
	// Rolled back, the setup is gone, and workers join again
	exec(`UPDATE rollbacks SET status = 'done' WHERE cluster_id = $1`)
	exec(`DELETE FROM setup_runs WHERE cluster_id = $1`)
	if _, err := store.AddWorker(ctx, worker("w1")); err != nil {
		t.Errorf("after the rollback: err = %v", err)
	}
	if _, err := store.AddWorker(ctx, New{ClusterID: uuid.New(), Name: "w2", Address: "10.0.0.9", SSHPort: 22, SSHUser: "root"}); !errors.Is(err, ErrClusterNotFound) {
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
	if err := <-added; !errors.Is(err, ErrSetUp) {
		t.Errorf("err = %v, want ErrSetUp", err)
	}
}
