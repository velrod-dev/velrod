// Package jobs runs Velrod's background work on River, a job queue stored in Postgres.
package jobs

import (
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
)

// Schema is the Postgres schema holding River's tables; the goose migrations create it.
const Schema = "river"

const defaultQueueWorkers = 10

// NewClient returns a River client. Given workers, it can be started to process jobs, which
// is the worker's role. Given nil, it can only insert jobs, which is all the API needs.
func NewClient(pool *pgxpool.Pool, workers *river.Workers) (*river.Client[pgx.Tx], error) {
	cfg := &river.Config{
		Schema:  Schema,
		Logger:  slog.Default(),
		Workers: workers,
	}
	if workers != nil {
		cfg.Queues = map[string]river.QueueConfig{
			river.QueueDefault: {MaxWorkers: defaultQueueWorkers},
		}
	}
	return river.NewClient(riverpgxv5.New(pool), cfg)
}
