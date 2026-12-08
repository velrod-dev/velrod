package setup

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/precheck"
	"github.com/velrod-dev/velrod/apps/server/internal/rollback"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestClusterRunsLeaveOutNodeRuns(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	setups, checks, rollbacks := NewStore(pool, inserter), precheck.NewStore(pool, inserter), rollback.NewStore(pool)
	c := createCluster(t, pool, "prod", 1)
	cp, worker := c.Nodes[0].ID, c.Nodes[1].ID
	// Each statement a moment after the last, so the newest is the latest
	row := func(query string, args ...any) uuid.UUID {
		t.Helper()
		time.Sleep(2 * time.Millisecond)
		var id uuid.UUID
		if err := pool.QueryRow(ctx, query+` RETURNING id`, args...).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	result := func(run, node uuid.UUID, status string) {
		t.Helper()
		exec(`INSERT INTO precheck_results (run_id, node_id, position, check_id, title, status, message)
			VALUES ($1, $2, 0, 'memory', 'Memory', $3, 'Found.')`, run, node, status)
	}

	// The cluster passed its checks; a newer check of the worker alone is under way
	clusterCheck := row(`INSERT INTO precheck_runs (cluster_id, status) VALUES ($1, 'done')`, c.ID)
	result(clusterCheck, cp, "passed")
	result(clusterCheck, worker, "passed")
	nodeCheck := row(`INSERT INTO precheck_runs (cluster_id, node_id) VALUES ($1, $2)`, c.ID, worker)
	if latest, err := checks.Latest(ctx, c.ID); err != nil || latest.ID != clusterCheck {
		t.Errorf("the cluster's latest check = %v, %v; want its own, %v", latest.ID, err, clusterCheck)
	}
	if _, err := checks.Start(ctx, c.ID); !errors.Is(err, scope.ErrChecking) {
		t.Errorf("checking the cluster while its worker is checked: err = %v, want scope.ErrChecking", err)
	}
	if _, err := setups.Start(ctx, c.ID); !errors.Is(err, scope.ErrChecking) {
		t.Errorf("setting up while the worker is checked: err = %v, want scope.ErrChecking", err)
	}
	// The worker's own check failing doesn't stop the cluster's setup, which goes by the cluster's check
	exec(`UPDATE precheck_runs SET status = 'done' WHERE id = $1`, nodeCheck)
	result(nodeCheck, worker, "failed")

	nodeSetup := row(`INSERT INTO setup_runs (cluster_id, node_id) VALUES ($1, $2)`, c.ID, worker)
	if _, err := setups.Start(ctx, c.ID); !errors.Is(err, scope.ErrSettingUp) {
		t.Errorf("setting up the cluster while its worker is set up: err = %v, want scope.ErrSettingUp", err)
	}
	exec(`UPDATE setup_runs SET status = 'failed' WHERE id = $1`, nodeSetup)
	run, err := setups.Start(ctx, c.ID)
	if err != nil {
		t.Fatalf("setting up the cluster: %v", err)
	}
	row(`INSERT INTO setup_runs (cluster_id, node_id, status) VALUES ($1, $2, 'failed')`, c.ID, worker)
	if latest, err := setups.Latest(ctx, c.ID); err != nil || latest.ID != run.ID {
		t.Errorf("the cluster's latest setup = %v, %v; want its own, %v", latest.ID, err, run.ID)
	}

	// The worker being rolled back on its own, on the way to being removed, doesn't make it the cluster's rollback
	exec(`UPDATE setup_runs SET status = 'failed' WHERE id = $1`, run.ID)
	nodeRollback := row(`INSERT INTO rollbacks (cluster_id, node_id, step, then_delete) VALUES ($1, $2, 'setup', true)`, c.ID, worker)
	if latest, err := rollbacks.Latest(ctx, c.ID); !errors.Is(err, rollback.ErrNone) {
		t.Errorf("the cluster's latest rollback = %v, %v; want none", latest.ID, err)
	}
	if got, err := clusters.NewStore(pool).Get(ctx, c.ID); err != nil || got.Deleting {
		t.Errorf("cluster deleting = %v, %v; want false while only a node is removed", got.Deleting, err)
	}
	if _, err := setups.StartRollback(ctx, c.ID); !errors.Is(err, scope.ErrRollingBack) {
		t.Errorf("rolling the cluster back while its worker is: err = %v, want scope.ErrRollingBack", err)
	}

	// Done, the node's rollback leaves the cluster's failed setup to pick up where it stopped
	exec(`UPDATE rollbacks SET status = 'done' WHERE id = $1`, nodeRollback)
	if _, err := setups.Start(ctx, c.ID); err != nil {
		t.Fatalf("setting up again: %v", err)
	}
	var kept bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM setup_runs WHERE id = $1)`, run.ID).Scan(&kept); err != nil || kept {
		t.Errorf("the failed setup is still there (%v, %v); the new one should have taken it over", kept, err)
	}
}
