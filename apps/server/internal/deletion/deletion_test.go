package deletion

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/rollback"
)

func createCluster(t *testing.T, pool *pgxpool.Pool, name string) clusters.Cluster {
	t.Helper()
	c, err := clusters.NewStore(pool).Create(t.Context(), clusters.New{
		Name: name, KubernetesVersion: "1.37", ContainerRuntime: clusters.RuntimeContainerd, CNI: clusters.CNIFlannel,
		PodNetworkCIDR: "10.244.0.0/16", ServiceCIDR: "10.96.0.0/12", DNSDomain: "cluster.local",
		Nodes: []nodes.New{{Role: nodes.RoleControlPlane, Name: "cp-1", Address: name + "-cp.example.com", SSHPort: 22, SSHUser: "root"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// run records a check or a setup of the cluster, as the table has them, with the status given.
func run(t *testing.T, pool *pgxpool.Pool, table string, clusterID uuid.UUID, status string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `INSERT INTO `+table+` (cluster_id, status) VALUES ($1, $2)`, clusterID, status); err != nil {
		t.Fatal(err)
	}
}

func TestDelete(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	cs := clusters.NewStore(pool)
	gone := func(t *testing.T, id uuid.UUID) {
		t.Helper()
		if _, err := cs.Get(ctx, id); err != clusters.ErrNotFound {
			t.Errorf("the cluster is still there: %v", err)
		}
	}
	jobKind := func(t *testing.T, r *rollback.Rollback) string {
		t.Helper()
		var kind string
		if err := pool.QueryRow(ctx, `SELECT kind FROM river.river_job WHERE args->>'rollbackId' = $1`, r.ID.String()).Scan(&kind); err != nil {
			t.Fatal(err)
		}
		return kind
	}

	if _, err := store.Delete(ctx, uuid.New(), true); err != ErrClusterNotFound {
		t.Errorf("an unknown cluster: err = %v", err)
	}

	t.Run("from Velrod only", func(t *testing.T) {
		c := createCluster(t, pool, "forget")
		run(t, pool, "precheck_runs", c.ID, "done")
		run(t, pool, "setup_runs", c.ID, "done")
		if r, err := store.Delete(ctx, c.ID, false); r != nil || err != nil {
			t.Fatalf("Delete = %+v, %v", r, err)
		}
		gone(t, c.ID)
	})

	t.Run("rolling the setup back first", func(t *testing.T) {
		c := createCluster(t, pool, "set-up")
		run(t, pool, "precheck_runs", c.ID, "done")
		run(t, pool, "setup_runs", c.ID, "done")
		r, err := store.Delete(ctx, c.ID, true)
		if err != nil || r == nil || r.Step != rollback.StepSetup || !r.ThenDelete || r.UndoFixes || r.Status != rollback.Queued {
			t.Fatalf("Delete = %+v, %v", r, err)
		}
		if kind := jobKind(t, r); kind != "setup-rollback" {
			t.Errorf("queued a %s job", kind)
		}
		if got, err := cs.Get(ctx, c.ID); err != nil || !got.Deleting {
			t.Errorf("the cluster isn't deleting: %+v, %v", got, err)
		}
		// Deleting it again waits for that to finish
		if _, err := store.Delete(ctx, c.ID, false); err != ErrRollingBack {
			t.Errorf("Delete while it rolls back: err = %v", err)
		}
	})

	t.Run("rolling the checks back first, undoing their fixes", func(t *testing.T) {
		c := createCluster(t, pool, "checked")
		run(t, pool, "precheck_runs", c.ID, "done")
		r, err := store.Delete(ctx, c.ID, true)
		if err != nil || r == nil || r.Step != rollback.StepChecks || !r.ThenDelete || !r.UndoFixes {
			t.Fatalf("Delete = %+v, %v", r, err)
		}
		if kind := jobKind(t, r); kind != "checks-rollback" {
			t.Errorf("queued a %s job", kind)
		}
	})

	t.Run("with nothing to roll back", func(t *testing.T) {
		c := createCluster(t, pool, "fresh")
		if r, err := store.Delete(ctx, c.ID, true); r != nil || err != nil {
			t.Fatalf("Delete = %+v, %v", r, err)
		}
		gone(t, c.ID)
	})

	t.Run("while something runs on the nodes", func(t *testing.T) {
		c := createCluster(t, pool, "busy")
		run(t, pool, "precheck_runs", c.ID, "running")
		if _, err := store.Delete(ctx, c.ID, false); err != ErrChecking {
			t.Errorf("while checking: err = %v", err)
		}
		if _, err := pool.Exec(ctx, `UPDATE precheck_runs SET status = 'done' WHERE cluster_id = $1`, c.ID); err != nil {
			t.Fatal(err)
		}
		run(t, pool, "setup_runs", c.ID, "queued")
		if _, err := store.Delete(ctx, c.ID, true); err != ErrSettingUp {
			t.Errorf("while setting up: err = %v", err)
		}
		if got, err := cs.Get(ctx, c.ID); err != nil || got.Deleting {
			t.Errorf("after refusing: %+v, %v", got, err)
		}
	})
}
