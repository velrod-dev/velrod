package metrics

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
)

// MaintenanceArgs is the periodic job that averages nodes' and Pods' samples every 5 minutes, and drops what Velrod no
// longer keeps.
type MaintenanceArgs struct{}

func (MaintenanceArgs) Kind() string { return "metrics-maintenance" }

// InsertOpts tries once, since the next run comes soon and picks up where this one left off.
func (MaintenanceArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 1} }

// Periodic runs the job as each 5 minutes of samples ends, and when the worker starts.
func Periodic() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(averageStep), func() (river.JobArgs, *river.InsertOpts) { return MaintenanceArgs{}, nil },
		&river.PeriodicJobOpts{ID: MaintenanceArgs{}.Kind(), RunOnStart: true})
}

// MaintenanceWorker averages samples and drops old ones.
type MaintenanceWorker struct {
	river.WorkerDefaults[MaintenanceArgs]
	store *Store
}

// NewMaintenanceWorker returns a MaintenanceWorker over the samples in pool.
func NewMaintenanceWorker(pool *pgxpool.Pool) *MaintenanceWorker {
	return &MaintenanceWorker{store: NewStore(pool)}
}

func (w *MaintenanceWorker) Work(ctx context.Context, _ *river.Job[MaintenanceArgs]) error {
	now := time.Now()
	if err := w.store.average(ctx, now); err != nil {
		return err
	}
	if err := w.store.averagePods(ctx, now); err != nil {
		return err
	}
	return w.store.dropOld(ctx, now)
}
