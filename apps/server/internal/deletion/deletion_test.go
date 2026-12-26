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
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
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
		if _, err := store.Delete(ctx, c.ID, false); err != scope.ErrRollingBack {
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

	t.Run("connected, with nothing of Velrod's to roll back", func(t *testing.T) {
		c := createCluster(t, pool, "found")
		if _, err := pool.Exec(ctx, `UPDATE nodes SET connected = true WHERE cluster_id = $1`, c.ID); err != nil {
			t.Fatal(err)
		}
		if r, err := store.Delete(ctx, c.ID, true); r != nil || err != nil {
			t.Fatalf("Delete = %+v, %v; want it gone now, its nodes left as someone else set them up", r, err)
		}
		gone(t, c.ID)
	})

	t.Run("while something runs on the nodes", func(t *testing.T) {
		c := createCluster(t, pool, "busy")
		run(t, pool, "precheck_runs", c.ID, "running")
		if _, err := store.Delete(ctx, c.ID, false); err != scope.ErrChecking {
			t.Errorf("while checking: err = %v", err)
		}
		if _, err := pool.Exec(ctx, `UPDATE precheck_runs SET status = 'done' WHERE cluster_id = $1`, c.ID); err != nil {
			t.Fatal(err)
		}
		run(t, pool, "setup_runs", c.ID, "queued")
		if _, err := store.Delete(ctx, c.ID, true); err != scope.ErrSettingUp {
			t.Errorf("while setting up: err = %v", err)
		}
		if got, err := cs.Get(ctx, c.ID); err != nil || got.Deleting {
			t.Errorf("after refusing: %+v, %v", got, err)
		}
	})
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestDeleteNode(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	ns := nodes.NewStore(pool)
	worker := func(t *testing.T, c clusters.Cluster, name string) uuid.UUID {
		t.Helper()
		n, err := ns.AddWorker(ctx, nodes.New{ClusterID: c.ID, Name: name, Address: c.Name + "-" + name + ".example.com", SSHPort: 22, SSHUser: "root"})
		if err != nil {
			t.Fatal(err)
		}
		return n.ID
	}
	exec := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	// setUp records a done setup of the whole cluster that took each node given through a stage
	setUp := func(t *testing.T, c clusters.Cluster, ids ...uuid.UUID) {
		t.Helper()
		var run uuid.UUID
		if err := pool.QueryRow(ctx, `INSERT INTO setup_runs (cluster_id, status) VALUES ($1, 'done') RETURNING id`, c.ID).Scan(&run); err != nil {
			t.Fatal(err)
		}
		for _, id := range ids {
			exec(t, `INSERT INTO setup_stages (run_id, node_id, stage, position, status) VALUES ($1, $2, 'packages', 0, 'done')`, run, id)
		}
	}
	gone := func(t *testing.T, id uuid.UUID) {
		t.Helper()
		if _, err := ns.Get(ctx, id); err != nodes.ErrNotFound {
			t.Errorf("the node is still there: %v", err)
		}
	}

	if _, err := store.DeleteNode(ctx, uuid.New(), true); err != ErrNodeNotFound {
		t.Errorf("an unknown node: err = %v", err)
	}
	c := createCluster(t, pool, "prod")
	if _, err := store.DeleteNode(ctx, c.Nodes[0].ID, false); err != ErrControlPlane {
		t.Errorf("the control plane: err = %v, want ErrControlPlane", err)
	}

	t.Run("one that holds volumes", func(t *testing.T) {
		c := createCluster(t, pool, "keeps")
		w := worker(t, c, "w1")
		setUp(t, c, c.Nodes[0].ID, w)
		exec(t, `WITH p AS (INSERT INTO projects (name) VALUES ('Shop') RETURNING id),
				e AS (INSERT INTO environments (project_id, name, cluster_id, namespace) SELECT id, 'production', $1, 'shop' FROM p RETURNING id)
			INSERT INTO volumes (environment_id, name, claim, node_id) SELECT id, 'Files data', 'files-1', $2 FROM e`, c.ID, w)
		for _, rollBack := range []bool{false, true} {
			if _, err := store.DeleteNode(ctx, w, rollBack); err == nil || err.Error() != "Files data is on the disk of a node that would leave" {
				t.Errorf("rolled back first %v: err = %v", rollBack, err)
			}
		}
		// The whole cluster takes its volumes with it
		if _, err := store.Delete(ctx, c.ID, true); err != nil {
			t.Errorf("its cluster: %v", err)
		}
	})
	t.Run("a connected cluster's, that Velrod joined and holds volumes", func(t *testing.T) {
		c := createCluster(t, pool, "found")
		exec(t, `UPDATE nodes SET connected = true WHERE cluster_id = $1`, c.ID)
		w := worker(t, c, "w1")
		setUp(t, c, w)
		exec(t, `INSERT INTO volumes (environment_id, name, claim, node_id) SELECT id, 'Late data', 'late-1', $1 FROM environments LIMIT 1`, w)
		if _, err := store.Delete(ctx, c.ID, true); err == nil || err.Error() != "Late data is on the disk of a node that would leave" {
			t.Errorf("rolled back: err = %v", err)
		}
		// From Velrod only, the cluster runs on with all it has
		if _, err := store.Delete(ctx, c.ID, false); err != nil {
			t.Errorf("from Velrod only: %v", err)
		}
	})

	t.Run("from Velrod only", func(t *testing.T) {
		c := createCluster(t, pool, "forget")
		w := worker(t, c, "w1")
		run(t, pool, "precheck_runs", c.ID, "done")
		setUp(t, c, c.Nodes[0].ID, w)
		if r, err := store.DeleteNode(ctx, w, false); r != nil || err != nil {
			t.Fatalf("DeleteNode = %+v, %v", r, err)
		}
		gone(t, w)
		// The cluster stays set up, with its control plane
		if got, err := clusters.NewStore(pool).Get(ctx, c.ID); err != nil || !got.SetUp || len(got.Nodes) != 1 {
			t.Errorf("the cluster = %+v, %v", got, err)
		}
	})

	t.Run("rolling its setup back first, its share of the cluster's", func(t *testing.T) {
		c := createCluster(t, pool, "set-up")
		w1, w2 := worker(t, c, "w1"), worker(t, c, "w2")
		run(t, pool, "precheck_runs", c.ID, "done")
		setUp(t, c, c.Nodes[0].ID, w1, w2)
		r, err := store.DeleteNode(ctx, w1, true)
		if err != nil || r == nil || r.Step != rollback.StepSetup || r.NodeID == nil || *r.NodeID != w1 || !r.ThenDelete || r.UndoFixes {
			t.Fatalf("DeleteNode = %+v, %v", r, err)
		}
		var kind string
		if err := pool.QueryRow(ctx, `SELECT kind FROM river.river_job WHERE args->>'rollbackId' = $1`, r.ID.String()).Scan(&kind); err != nil || kind != "setup-rollback" {
			t.Errorf("queued a %s job, %v", kind, err)
		}
		if n, err := ns.Get(ctx, w1); err != nil || n.Status != nodes.StatusRollingBack || !n.Removing {
			t.Errorf("w1 = %+v, %v; want it rolling back to be removed", n, err)
		}
		if n, err := ns.Get(ctx, w2); err != nil || n.Removing {
			t.Errorf("w2 = %+v, %v; want it staying", n, err)
		}
		// Removing it again waits for that; another worker goes beside it
		if _, err := store.DeleteNode(ctx, w1, false); err != scope.ErrRollingBack {
			t.Errorf("DeleteNode while it rolls back: err = %v", err)
		}
		if _, err := store.DeleteNode(ctx, w2, true); err != nil {
			t.Errorf("w2 beside w1: %v", err)
		}
	})

	t.Run("rolling its checks back first, undoing their fixes", func(t *testing.T) {
		c := createCluster(t, pool, "checked")
		w := worker(t, c, "w1")
		run(t, pool, "precheck_runs", c.ID, "done")
		r, err := store.DeleteNode(ctx, w, true)
		if err != nil || r == nil || r.Step != rollback.StepChecks || !r.ThenDelete || !r.UndoFixes || *r.NodeID != w {
			t.Fatalf("DeleteNode = %+v, %v", r, err)
		}
	})

	t.Run("one a connected cluster came with, leaving it", func(t *testing.T) {
		c := createCluster(t, pool, "found")
		w := worker(t, c, "w1")
		exec(t, `UPDATE nodes SET connected = true WHERE cluster_id = $1`, c.ID)
		// Nothing of Velrod's to undo, but it leaves the cluster as kubeadm removes a node, through its setup's rollback
		r, err := store.DeleteNode(ctx, w, true)
		if err != nil || r == nil || r.Step != rollback.StepSetup || r.NodeID == nil || *r.NodeID != w || !r.ThenDelete {
			t.Fatalf("DeleteNode = %+v, %v", r, err)
		}
		var kind string
		if err := pool.QueryRow(ctx, `SELECT kind FROM river.river_job WHERE args->>'rollbackId' = $1`, r.ID.String()).Scan(&kind); err != nil || kind != "setup-rollback" {
			t.Errorf("queued a %s job, %v", kind, err)
		}
		exec(t, `UPDATE rollbacks SET status = 'done' WHERE id = $1`, r.ID)
		if r, err := store.DeleteNode(ctx, w, false); r != nil || err != nil {
			t.Fatalf("from Velrod only: DeleteNode = %+v, %v", r, err)
		}
		gone(t, w)
	})

	t.Run("with nothing to roll back", func(t *testing.T) {
		c := createCluster(t, pool, "fresh")
		w := worker(t, c, "w1")
		if r, err := store.DeleteNode(ctx, w, true); r != nil || err != nil {
			t.Fatalf("DeleteNode = %+v, %v", r, err)
		}
		gone(t, w)
	})

	t.Run("only while its removal waits or runs", func(t *testing.T) {
		c := createCluster(t, pool, "removing")
		w := worker(t, c, "w1")
		removing := func(t *testing.T, want bool) {
			t.Helper()
			if n, err := ns.Get(ctx, w); err != nil || n.Removing != want {
				t.Errorf("removing = %v, %v; want %v", n.Removing, err, want)
			}
		}
		// A rollback that keeps the node, or one of the whole cluster, isn't its removal
		exec(t, `INSERT INTO rollbacks (cluster_id, node_id, step, status) VALUES ($1, $2, 'checks', 'running')`, c.ID, w)
		exec(t, `INSERT INTO rollbacks (cluster_id, step, status, then_delete) VALUES ($1, 'checks', 'queued', true)`, c.ID)
		removing(t, false)
		exec(t, `UPDATE rollbacks SET then_delete = true WHERE node_id = $1`, w)
		removing(t, true)
		exec(t, `UPDATE rollbacks SET status = 'failed' WHERE node_id = $1`, w)
		removing(t, false)
	})

	t.Run("while it, or its whole cluster, is busy", func(t *testing.T) {
		c := createCluster(t, pool, "busy")
		w := worker(t, c, "w1")
		exec(t, `INSERT INTO precheck_runs (cluster_id, node_id, status) VALUES ($1, $2, 'running')`, c.ID, w)
		if _, err := store.DeleteNode(ctx, w, false); err != scope.ErrChecking {
			t.Errorf("while it's checked: err = %v", err)
		}
		exec(t, `UPDATE precheck_runs SET status = 'done' WHERE cluster_id = $1`, c.ID)
		run(t, pool, "setup_runs", c.ID, "queued")
		if _, err := store.DeleteNode(ctx, w, true); err != scope.ErrSettingUp {
			t.Errorf("while the cluster is set up: err = %v", err)
		}
		exec(t, `UPDATE setup_runs SET status = 'done' WHERE cluster_id = $1`, c.ID)
		exec(t, `INSERT INTO rollbacks (cluster_id, step) VALUES ($1, 'setup')`, c.ID)
		if _, err := store.DeleteNode(ctx, w, false); err != scope.ErrRollingBack {
			t.Errorf("while the cluster is rolled back: err = %v", err)
		}
		if _, err := ns.Get(ctx, w); err != nil {
			t.Errorf("after refusing: %v", err)
		}
	})
}
