// Package jobs runs Velrod's background work on River, a job queue stored in Postgres.
package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
)

// Schema is the Postgres schema holding River's tables; the goose migrations create it.
const Schema = "river"

// Deploys is the queue of deploys, which each take as long as a rollout does: on the one everything else shares, a
// project's worth of them would hold up checks, setups and deletions.
const Deploys = "deploys"

const (
	defaultQueueWorkers = 10
	deployWorkers       = 20
	// On shutdown, running jobs get this long to finish before their contexts are cancelled
	softStopTimeout = 30 * time.Second
)

// NewClient returns a River client. Given workers, it can be started to process jobs, and the periodic ones, which
// is the worker's role. Given nil, it can only insert jobs, which is all the API needs.
func NewClient(pool *pgxpool.Pool, workers *river.Workers, periodic ...*river.PeriodicJob) (*river.Client[pgx.Tx], error) {
	cfg := &river.Config{
		Schema:  Schema,
		Logger:  slog.Default(),
		Workers: workers,
	}
	if workers != nil {
		cfg.Queues = map[string]river.QueueConfig{
			river.QueueDefault: {MaxWorkers: defaultQueueWorkers},
			Deploys:            {MaxWorkers: deployWorkers},
		}
		cfg.SoftStopTimeout = softStopTimeout
		cfg.PeriodicJobs = periodic
	}
	return river.NewClient(riverpgxv5.New(pool), cfg)
}

// Endless is the options of a job tried until it works, as a deletion is, since its cluster can be out of reach for as
// long as it takes: River's own count would drop it after three weeks. Its worker's NextRetry is NextTry's.
var Endless = river.InsertOpts{MaxAttempts: 10_000}

// NextTry is when an Endless job that failed its attempt is tried again: as River backs off, but within the hour.
func NextTry(attempt int) time.Time {
	wait := time.Hour
	if attempt < 8 {
		wait = time.Duration(attempt*attempt*attempt*attempt) * time.Second
	}
	return time.Now().Add(wait)
}

// NoneFor is SQL that's true when no job of the kinds in $1 can still work, its args holding the ID in column under key.
func NoneFor(key, column string) string {
	return fmt.Sprintf(`NOT EXISTS (SELECT 1 FROM %s.river_job j WHERE j.kind = ANY($1) AND j.args @> jsonb_build_object('%s', %s)
		AND j.state NOT IN ('completed', 'cancelled', 'discarded'))`, Schema, key, column)
}

// Interrupted returns the error that has River put a job back without counting the attempt, or nil unless the worker is stopping.
func Interrupted(ctx context.Context, err error) error {
	if !errors.Is(ctx.Err(), context.Canceled) || errors.Is(context.Cause(ctx), river.ErrJobCancelledRemotely) {
		return nil
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	return fmt.Errorf("%w: %w", ctx.Err(), err)
}
