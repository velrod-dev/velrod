package orphans

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/precheck"
	"github.com/velrod-dev/velrod/apps/server/internal/secrets"
	"github.com/velrod-dev/velrod/apps/server/internal/services"
	"github.com/velrod-dev/velrod/apps/server/internal/setup"
)

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestSweep(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := clusters.NewStore(pool).Create(ctx, clusters.New{
		Name: "prod", KubernetesVersion: "1.37", ContainerRuntime: clusters.RuntimeContainerd, CNI: clusters.CNIFlannel,
		PodNetworkCIDR: "10.244.0.0/16", ServiceCIDR: "10.96.0.0/12", DNSDomain: "cluster.local",
		Nodes: []nodes.New{{Role: nodes.RoleControlPlane, Name: "cp-1", Address: "cp.example.com", SSHPort: 22, SSHUser: "root"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	node := c.Nodes[0].ID
	checks, err := precheck.NewStore(pool, inserter).Start(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Rows whose jobs River's cleaner has deleted, and a finished setup
	insert := func(query string, args ...any) uuid.UUID {
		t.Helper()
		var id uuid.UUID
		if err := pool.QueryRow(ctx, query, args...).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	done := insert(`INSERT INTO setup_runs (cluster_id, status, finished_at) VALUES ($1, 'done', now()) RETURNING id`, c.ID)
	setupRun := insert(`INSERT INTO setup_runs (cluster_id, status) VALUES ($1, 'running') RETURNING id`, c.ID)
	insert(`INSERT INTO setup_stages (run_id, node_id, stage, position, status) VALUES ($1, $2, 'packages', 0, 'running') RETURNING run_id`, setupRun, node)
	insert(`INSERT INTO setup_stages (run_id, node_id, stage, position) VALUES ($1, $2, 'join', 1) RETURNING run_id`, setupRun, node)
	rollback := insert(`INSERT INTO rollbacks (cluster_id, step) VALUES ($1, 'setup') RETURNING id`, c.ID)
	// Upgrades are setup runs too, worked by jobs of their own kind: one whose job is gone, and one River can still work.
	// So are renewals of certificates
	run := func(name, columns, values string) uuid.UUID {
		t.Helper()
		other, err := clusters.NewStore(pool).Create(ctx, clusters.New{
			Name: name, KubernetesVersion: "1.37", ContainerRuntime: clusters.RuntimeContainerd, CNI: clusters.CNIFlannel,
			PodNetworkCIDR: "10.244.0.0/16", ServiceCIDR: "10.96.0.0/12", DNSDomain: "cluster.local",
			Nodes: []nodes.New{{Role: nodes.RoleControlPlane, Name: "cp-1", Address: name + ".example.com", SSHPort: 22, SSHUser: "root"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return insert(`INSERT INTO setup_runs (cluster_id, status, `+columns+`) VALUES ($1, 'running', `+values+`) RETURNING id`, other.ID)
	}
	upgrade := func(name string) uuid.UUID {
		return run(name, "kind, from_release, to_release, mode", "'upgrade', '1.37.3', '1.37.4', 'one-at-a-time'")
	}
	orphanUpgrade, liveUpgrade, orphanRenewal := upgrade("staging"), upgrade("edge"), run("lab", "kind", "'certificates'")
	if _, err := inserter.Insert(ctx, setup.UpgradeArgs{RunID: liveUpgrade, Workers: 1, Mode: setup.UpgradeOneAtATime}, nil); err != nil {
		t.Fatal(err)
	}

	if err := Sweep(ctx, pool); err != nil {
		t.Fatal(err)
	}
	status(t, pool, "setup_runs", orphanUpgrade, "failed", "Velrod couldn't finish the upgrade: the worker stopped part way, with no tries left.")
	status(t, pool, "setup_runs", liveUpgrade, "running", "")
	status(t, pool, "setup_runs", orphanRenewal, "failed", "Velrod couldn't finish renewing the certificates: the worker stopped part way, with no tries left.")
	// River can still work the checks' job, so they stay as they were
	status(t, pool, "precheck_runs", checks.ID, "queued", "")
	status(t, pool, "setup_runs", done, "done", "")
	status(t, pool, "setup_runs", setupRun, "failed", "Velrod couldn't finish the setup: the worker stopped part way, with no tries left.")
	status(t, pool, "rollbacks", rollback, "failed", "Velrod couldn't finish the rollback: the worker stopped part way, with no tries left.")
	var stages []string
	rows, _ := pool.Query(ctx, `SELECT status FROM setup_stages WHERE run_id = $1 ORDER BY position`, setupRun)
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		stages = append(stages, s)
	}
	if err := rows.Err(); err != nil || len(stages) != 2 || stages[0] != "failed" || stages[1] != "pending" {
		t.Errorf("stages = %v, %v, want the running one failed", stages, err)
	}

	// River's rescuer discards the checks' job on its last attempt
	if _, err := pool.Exec(ctx, `UPDATE `+jobs.Schema+`.river_job SET state = 'discarded', finalized_at = now() WHERE kind = $1`, precheck.Args{}.Kind()); err != nil {
		t.Fatal(err)
	}
	if err := Sweep(ctx, pool); err != nil {
		t.Fatal(err)
	}
	status(t, pool, "precheck_runs", checks.ID, "failed", "Velrod couldn't finish the checks: the worker stopped part way, with no tries left.")
	for table, id := range map[string]uuid.UUID{"precheck_logs": checks.ID, "setup_logs": setupRun, "rollback_logs": rollback} {
		var lines int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE run_id = $1 AND level = 'error'`, id).Scan(&lines); err != nil || lines != 1 {
			t.Errorf("%s: %d error lines, %v, want the one saying why", table, lines, err)
		}
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestSweepDeploys(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := clusters.NewStore(pool).Create(ctx, clusters.New{
		Name: "prod", KubernetesVersion: "1.37", ContainerRuntime: clusters.RuntimeContainerd, CNI: clusters.CNIFlannel,
		PodNetworkCIDR: "10.244.0.0/16", ServiceCIDR: "10.96.0.0/12", DNSDomain: "cluster.local",
		Nodes: []nodes.New{{Role: nodes.RoleControlPlane, Name: "cp-1", Address: "cp.example.com", SSHPort: 22, SSHUser: "root"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	project := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO projects (id, name) VALUES ($1, 'shop')`, project); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO environments (project_id, name, cluster_id, namespace) VALUES ($1, 'production', $2, 'shop')`, project, c.ID); err != nil {
		t.Fatal(err)
	}
	box, err := secrets.New(bytes.Repeat([]byte{7}, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	store := services.NewStore(pool, inserter, box)
	settings := services.Settings{Image: "nginx:1.29", CPU: 100, Memory: 64, Replicas: 1}
	queued := func(name string) uuid.UUID {
		t.Helper()
		svc, err := store.Create(ctx, project, services.New{Name: name, Settings: settings, Deploy: true})
		if err != nil {
			t.Fatal(err)
		}
		return svc.Latest.ID
	}
	orphan, waiting := queued("api"), queued("web")
	// River's cleaner deleted one release's job
	if _, err := pool.Exec(ctx, `DELETE FROM `+jobs.Schema+`.river_job WHERE args->>'releaseId' = $1`, orphan.String()); err != nil {
		t.Fatal(err)
	}

	if err := Sweep(ctx, pool); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[uuid.UUID]services.ReleaseStatus{orphan: services.ReleaseFailed, waiting: services.ReleaseQueued} {
		r, err := store.Release(ctx, id)
		if err != nil || r.Status != want {
			t.Errorf("release %s: %s, %v; want %s", id, r.Status, err, want)
		}
	}
	if r, _ := store.Release(ctx, orphan); r.Reason != "Velrod couldn't finish the deploy: the worker stopped part way, with no tries left." {
		t.Errorf("reason %q", r.Reason)
	}
	r, _ := store.Release(ctx, orphan)
	if events, _ := store.Events(ctx, r.ServiceID, 10); len(events) != 1 || events[0].Kind != services.EventDeployFailed ||
		events[0].Message != "v1 failed: "+r.Reason {
		t.Errorf("events %+v", events)
	}
	if lines, _ := store.Logs(ctx, orphan, 0, 10); len(lines) != 1 || lines[0].Level != "error" {
		t.Errorf("log %+v, want the line saying why", lines)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestSweepRunsWhenTheWorkerStarts(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	workers := river.NewWorkers()
	river.AddWorker(workers, NewWorker(pool, services.NewStore(pool, nil, nil)))
	worker, err := jobs.NewClient(pool, workers, Periodic())
	if err != nil {
		t.Fatal(err)
	}
	completed, cancel := worker.Subscribe(river.EventKindJobCompleted)
	defer cancel()
	if err := worker.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stopCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if err := worker.Stop(stopCtx); err != nil {
			t.Errorf("stop worker: %v", err)
		}
	})
	select {
	case event := <-completed:
		if event.Job.Kind != (Args{}).Kind() {
			t.Errorf("completed a %s job, want the sweep", event.Job.Kind)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the sweep did not run")
	}
}

func status(t *testing.T, pool *pgxpool.Pool, table string, id uuid.UUID, want, wantError string) {
	t.Helper()
	var got, gotError string
	err := pool.QueryRow(t.Context(), `SELECT status, coalesce(error, '') FROM `+table+` WHERE id = $1`, id).Scan(&got, &gotError)
	if err != nil || got != want || gotError != wantError {
		t.Errorf("%s %s: %q, %q, %v; want %q, %q", table, id, got, gotError, err, want, wantError)
	}
}
