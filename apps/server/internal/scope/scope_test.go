package scope_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

func createCluster(t *testing.T, pool *pgxpool.Pool, name string) clusters.Cluster {
	t.Helper()
	c, err := clusters.NewStore(pool).Create(t.Context(), clusters.New{
		Name: name, KubernetesVersion: "1.37", ContainerRuntime: clusters.RuntimeContainerd, CNI: clusters.CNIFlannel,
		PodNetworkCIDR: "10.244.0.0/16", ServiceCIDR: "10.96.0.0/12", DNSDomain: "cluster.local",
		Nodes: []nodes.New{
			{Role: nodes.RoleControlPlane, Name: "cp-1", Address: name + "-cp.example.com", SSHPort: 22, SSHUser: "root"},
			{Role: nodes.RoleWorker, Name: "w1", Address: name + "-w1.example.com", SSHPort: 22, SSHUser: "root"},
			{Role: nodes.RoleWorker, Name: "w2", Address: name + "-w2.example.com", SSHPort: 22, SSHUser: "root"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// lock locks in a transaction of its own, which it ends
func lock(t *testing.T, pool *pgxpool.Pool, f func(tx pgx.Tx) (scope.Busy, error)) (scope.Busy, error) {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	return f(tx)
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestLockSeesTheRunsInTheWay(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	c := createCluster(t, pool, "prod")
	w1, w2 := c.Nodes[1].ID, c.Nodes[2].ID
	ofCluster := func(t *testing.T) scope.Busy {
		t.Helper()
		busy, err := lock(t, pool, func(tx pgx.Tx) (scope.Busy, error) {
			_, busy, err := scope.LockCluster(ctx, tx, c.ID)
			return busy, err
		})
		if err != nil {
			t.Fatal(err)
		}
		return busy
	}
	ofNode := func(t *testing.T, id uuid.UUID) scope.Busy {
		t.Helper()
		busy, err := lock(t, pool, func(tx pgx.Tx) (scope.Busy, error) {
			s, busy, err := scope.LockNode(ctx, tx, id)
			if err == nil && (s.Cluster != c.ID || s.Node == nil || *s.Node != id) {
				t.Errorf("LockNode's scope = %+v", s)
			}
			return busy, err
		})
		if err != nil {
			t.Fatal(err)
		}
		return busy
	}
	exec := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}

	if busy := ofCluster(t); len(busy) > 0 || busy.Err() != nil {
		t.Errorf("an idle cluster: %+v, %v", busy, busy.Err())
	}
	// w1's own check stands in the way of the cluster and of w1, but not of w2, which goes beside it
	exec(t, `INSERT INTO precheck_runs (cluster_id, node_id) VALUES ($1, $2)`, c.ID, w1)
	if busy := ofCluster(t); !errors.Is(busy.Err(), scope.ErrChecking) {
		t.Errorf("the cluster while w1 is checked: %+v", busy)
	}
	if busy := ofNode(t, w1); !errors.Is(busy.Err(), scope.ErrChecking) {
		t.Errorf("w1 while it's checked: %+v", busy)
	}
	if busy := ofNode(t, w2); len(busy) > 0 {
		t.Errorf("w2 beside w1's check: %+v", busy)
	}
	// A run of the whole cluster stands in the way of every node; done runs of anything don't
	exec(t, `UPDATE precheck_runs SET status = 'done'`)
	exec(t, `INSERT INTO setup_runs (cluster_id) VALUES ($1)`, c.ID)
	exec(t, `INSERT INTO rollbacks (cluster_id, node_id, step) VALUES ($1, $2, 'checks')`, c.ID, w1)
	if busy := ofNode(t, w2); !slices.Equal(busy, scope.Busy{scope.ErrSettingUp}) {
		t.Errorf("w2 while the cluster is set up: %+v", busy)
	}
	if busy := ofCluster(t); !slices.Equal(busy, scope.Busy{scope.ErrSettingUp, scope.ErrRollingBack}) {
		t.Errorf("the cluster while it's set up and w1 rolled back: %+v", busy)
	}
	// An upgrade is a setup run of its own kind, which says so
	exec(t, `UPDATE setup_runs SET status = 'done'`)
	exec(t, `UPDATE rollbacks SET status = 'done'`)
	exec(t, `INSERT INTO setup_runs (cluster_id, kind, from_release, to_release, mode) VALUES ($1, 'upgrade', '1.37.3', '1.37.4', 'one-at-a-time')`, c.ID)
	if busy := ofNode(t, w1); !slices.Equal(busy, scope.Busy{scope.ErrUpgrading}) {
		t.Errorf("w1 while the cluster is upgraded: %+v", busy)
	}

	exec(t, `UPDATE setup_runs SET status = 'done'`)
	// Every kind of run the database takes stands in the way with an error of its own
	rows, _ := pool.Query(ctx, `SELECT DISTINCT m[1] FROM pg_constraint, regexp_matches(pg_get_constraintdef(oid), '''([a-z-]+)''::', 'g') m
		WHERE conname = 'setup_runs_kind_check'`)
	kinds, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(kinds) < 4 {
		t.Fatalf("kinds = %q, %v", kinds, err)
	}
	said := map[error]bool{}
	for _, kind := range kinds {
		exec(t, `INSERT INTO setup_runs (cluster_id, kind, from_release, to_release, mode) SELECT $1, k, CASE k WHEN 'upgrade' THEN '1.37.3' END,
			CASE k WHEN 'upgrade' THEN '1.37.4' END, CASE k WHEN 'upgrade' THEN 'one-at-a-time' END FROM (SELECT $2::text) t (k)`, c.ID, kind)
		busy := ofCluster(t)
		if len(busy) != 1 || said[busy.Err()] {
			t.Errorf("the cluster during a run of the kind %s: %v", kind, busy)
		}
		said[busy.Err()] = true
		exec(t, `UPDATE setup_runs SET status = 'done'`)
	}

	// Unknown, or gone, as when a node is deleted with its cluster while the lock waits
	if _, err := lock(t, pool, func(tx pgx.Tx) (scope.Busy, error) {
		_, busy, err := scope.LockCluster(ctx, tx, uuid.New())
		return busy, err
	}); !errors.Is(err, scope.ErrClusterNotFound) {
		t.Errorf("an unknown cluster: err = %v", err)
	}
	if _, err := lock(t, pool, func(tx pgx.Tx) (scope.Busy, error) {
		_, busy, err := scope.LockNode(ctx, tx, uuid.New())
		return busy, err
	}); !errors.Is(err, scope.ErrNodeNotFound) {
		t.Errorf("an unknown node: err = %v", err)
	}
	other := createCluster(t, pool, "staging")
	if _, err := lock(t, pool, func(tx pgx.Tx) (scope.Busy, error) {
		return scope.Lock(ctx, tx, scope.Scope{Cluster: other.ID, Node: &w2})
	}); !errors.Is(err, scope.ErrNodeNotFound) {
		t.Errorf("a node of another cluster: err = %v", err)
	}
}

// What changes a cluster's services waits for an upgrade and a rollback of the whole cluster, which wait for deploys
// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestServicesAndUpgradesTakeTurns(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	c := createCluster(t, pool, "prod")
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	held := func(want error) {
		t.Helper()
		if err := scope.Hold(ctx, pool, c.ID); !errors.Is(err, want) {
			t.Errorf("Hold = %v, want %v", err, want)
		}
	}
	held(nil)
	// A node that joins, or leaves, is no reason to wait
	exec(`INSERT INTO setup_runs (cluster_id, node_id) VALUES ($1, $2)`, c.ID, c.Nodes[1].ID)
	exec(`INSERT INTO rollbacks (cluster_id, node_id, step) VALUES ($1, $2, 'setup')`, c.ID, c.Nodes[2].ID)
	held(nil)
	exec(`UPDATE setup_runs SET status = 'done'`)
	exec(`UPDATE rollbacks SET status = 'done'`)
	exec(`INSERT INTO setup_runs (cluster_id, kind, from_release, to_release, mode) VALUES ($1, 'upgrade', '1.37.3', '1.37.4', 'one-at-a-time')`, c.ID)
	held(scope.ErrUpgrading)
	exec(`UPDATE setup_runs SET status = 'done'`)
	exec(`INSERT INTO setup_runs (cluster_id, kind) VALUES ($1, 'certificates')`, c.ID)
	held(scope.ErrRenewing)
	exec(`UPDATE setup_runs SET status = 'done'`)
	// How public traffic comes in changes beside them
	exec(`INSERT INTO setup_runs (cluster_id, kind) VALUES ($1, 'gateway')`, c.ID)
	held(nil)
	exec(`UPDATE setup_runs SET status = 'done'`)
	exec(`INSERT INTO rollbacks (cluster_id, step) VALUES ($1, 'upgrade')`, c.ID)
	held(scope.ErrRollingBack)
	if err := scope.Hold(ctx, pool, uuid.New()); !errors.Is(err, scope.ErrClusterNotFound) {
		t.Errorf("an unknown cluster: %v", err)
	}

	deploying := func() (err error) {
		t.Helper()
		if _, lockErr := lock(t, pool, func(tx pgx.Tx) (scope.Busy, error) {
			err = scope.Deploying(ctx, tx, c.ID)
			return nil, nil
		}); lockErr != nil {
			t.Fatal(lockErr)
		}
		return err
	}
	exec(`WITH p AS (INSERT INTO projects (name) VALUES ('Shop') RETURNING id),
			e AS (INSERT INTO environments (project_id, name, cluster_id, namespace) SELECT id, 'production', $1, 'shop' FROM p RETURNING id),
			s AS (INSERT INTO services (project_id, name, hostname) SELECT id, 'API', 'api' FROM p RETURNING id)
		INSERT INTO releases (service_id, environment_id, number, settings) SELECT s.id, e.id, 1, '{}' FROM s, e`, c.ID)
	if err := deploying(); err != nil {
		t.Errorf("with a release that waits: %v", err)
	}
	exec(`UPDATE releases SET status = 'deploying'`)
	if err := deploying(); !errors.Is(err, scope.ErrDeploying) {
		t.Errorf("with one that deploys: %v", err)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestDeleteTakesWhatTheScopeCovers(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	c := createCluster(t, pool, "prod")
	del := func(s scope.Scope) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := s.Delete(ctx, tx); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	del(scope.Scope{Cluster: c.ID, Node: &c.Nodes[1].ID})
	got, err := clusters.NewStore(pool).Get(ctx, c.ID)
	if err != nil || len(got.Nodes) != 2 {
		t.Fatalf("after deleting w1: %+v, %v", got, err)
	}
	del(scope.Scope{Cluster: c.ID})
	if _, err := clusters.NewStore(pool).Get(ctx, c.ID); !errors.Is(err, clusters.ErrNotFound) {
		t.Errorf("after deleting the cluster: err = %v", err)
	}
}
