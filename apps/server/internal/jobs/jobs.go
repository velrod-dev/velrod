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

const (
	defaultQueueWorkers = 10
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
		}
		cfg.SoftStopTimeout = softStopTimeout
		cfg.PeriodicJobs = periodic
	}
	return river.NewClient(riverpgxv5.New(pool), cfg)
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
