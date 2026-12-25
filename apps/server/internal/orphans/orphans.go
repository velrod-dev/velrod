// Package orphans fails runs and rollbacks left waiting or running once their River job is over, as when the worker dies on a last attempt.
package orphans

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/precheck"
	"github.com/velrod-dev/velrod/apps/server/internal/services"
	"github.com/velrod-dev/velrod/apps/server/internal/setup"
)

const interval = 5 * time.Minute

// Args is the periodic job that sweeps for orphans.
type Args struct{}

func (Args) Kind() string { return "orphans" }

// InsertOpts tries once, since the next sweep comes soon.
func (Args) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 1} }

// Periodic sweeps every few minutes, and when the worker starts.
func Periodic() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(interval), func() (river.JobArgs, *river.InsertOpts) { return Args{}, nil },
		&river.PeriodicJobOpts{ID: Args{}.Kind(), RunOnStart: true})
}

// Worker sweeps for orphans, then settles the services their deploys left without what's live.
type Worker struct {
	river.WorkerDefaults[Args]
	pool     *pgxpool.Pool
	services *services.Store
}

// NewWorker returns a Worker that sweeps pool, and settles the services in store.
func NewWorker(pool *pgxpool.Pool, store *services.Store) *Worker {
	return &Worker{pool: pool, services: store}
}

func (w *Worker) Work(ctx context.Context, _ *river.Job[Args]) error {
	return errors.Join(Sweep(ctx, w.pool), w.services.SettleAll(ctx))
}

// setupRuns fails the setup runs of the kind no job can still work, as a sweep's query does.
func setupRuns(kind string) string {
	return `WITH failed AS (
			UPDATE setup_runs r SET status = 'failed', error = $2, finished_at = now()
			WHERE r.kind = '` + kind + `' AND r.status IN ('queued', 'running') AND ` + jobs.NoneFor("runId", "r.id") + ` RETURNING r.id
		), stages AS (
			UPDATE setup_stages SET status = 'failed', error = $2, finished_at = now()
			WHERE run_id IN (SELECT id FROM failed) AND status = 'running'
		)
		INSERT INTO setup_logs (run_id, level, message) SELECT id, 'error', $2 FROM failed`
}

type sweep struct {
	what  string
	kinds []string
	// query fails the orphans with the message in $2, and logs it to each, returning a row per orphan
	query string
	error string
}

var sweeps = []sweep{
	{
		what:  "checks",
		kinds: []string{precheck.Args{}.Kind()},
		query: `WITH failed AS (
				UPDATE precheck_runs r SET status = 'failed', error = $2, finished_at = now()
				WHERE r.status IN ('queued', 'running') AND ` + jobs.NoneFor("runId", "r.id") + ` RETURNING r.id
			)
			INSERT INTO precheck_logs (run_id, level, message) SELECT id, 'error', $2 FROM failed`,
		error: "Velrod couldn't finish the checks",
	},
	{
		what:  "setups",
		kinds: []string{setup.Args{}.Kind()},
		query: setupRuns("setup"),
		error: "Velrod couldn't finish the setup",
	},
	{
		what:  "upgrades",
		kinds: []string{setup.UpgradeArgs{}.Kind()},
		query: setupRuns("upgrade"),
		error: "Velrod couldn't finish the upgrade",
	},
	{
		what:  "gateways",
		kinds: []string{setup.GatewayArgs{}.Kind()},
		query: setupRuns("gateway"),
		error: "Velrod couldn't finish changing how public traffic comes in",
	},
	{
		what:  "certificate renewals",
		kinds: []string{setup.RenewalArgs{}.Kind()},
		query: setupRuns("certificates"),
		error: "Velrod couldn't finish renewing the certificates",
	},
	{
		what:  "rollbacks",
		kinds: []string{setup.RollbackArgs{}.Kind(), precheck.RollbackArgs{}.Kind()},
		query: `WITH failed AS (
				UPDATE rollbacks r SET status = 'failed', error = $2, finished_at = now()
				WHERE r.status IN ('queued', 'running') AND ` + jobs.NoneFor("rollbackId", "r.id") + ` RETURNING r.id
			)
			INSERT INTO rollback_logs (run_id, level, message) SELECT id, 'error', $2 FROM failed`,
		error: "Velrod couldn't finish the rollback",
	},
	{
		what:  "deploys",
		kinds: []string{services.DeployArgs{}.Kind()},
		query: `WITH failed AS (
				UPDATE releases r SET status = 'failed', reason = $2, finished_at = now()
				WHERE r.status IN ('queued', 'deploying') AND ` + jobs.NoneFor("releaseId", "r.id") + ` RETURNING r.*
			), events AS (
				INSERT INTO service_events (service_id, environment_id, kind, message, release_number, actor_id, actor_name)
				SELECT service_id, environment_id, 'deploy_failed', 'v' || number || ' failed: ' || $2, number, requested_by, requested_by_name FROM failed
			)
			INSERT INTO release_logs (run_id, level, message) SELECT id, 'error', $2 FROM failed`,
		error: "Velrod couldn't finish the deploy",
	},
}

// Sweep fails every run, rollback and release waiting or running that no job can still work.
func Sweep(ctx context.Context, pool *pgxpool.Pool) error {
	for _, s := range sweeps {
		tag, err := pool.Exec(ctx, s.query, s.kinds, s.error+": the worker stopped part way, with no tries left.")
		if err != nil {
			return fmt.Errorf("sweep %s: %w", s.what, err)
		}
		if n := tag.RowsAffected(); n > 0 {
			slog.Warn("failed runs whose job ended without recording how they went", "kind", s.what, "count", n)
		}
	}
	return nil
}
