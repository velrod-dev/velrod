package services

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"k8s.io/client-go/kubernetes"

	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

// ClearArgs is the job that deletes what a release left in its cluster, for a service with none live: one that was
// cancelled where that couldn't be reached, whose replicas would go on running otherwise, their ports open.
type ClearArgs struct {
	ServiceID uuid.UUID `json:"serviceId"`
}

func (ClearArgs) Kind() string { return "clear_service" }

// InsertOpts has it tried until it works, as nothing else would.
func (ClearArgs) InsertOpts() river.InsertOpts { return jobs.Endless }

// ClearWorker deletes what releases left behind.
type ClearWorker struct {
	river.WorkerDefaults[ClearArgs]
	deployer *Deployer
}

// NewClearWorker returns a ClearWorker that deletes as d.
func NewClearWorker(d *Deployer) *ClearWorker { return &ClearWorker{deployer: d} }

// Timeout is a DeleteWorker's, whose work it does.
func (w *ClearWorker) Timeout(*river.Job[ClearArgs]) time.Duration { return deleteTimeout }

func (w *ClearWorker) NextRetry(job *river.Job[ClearArgs]) time.Time {
	return jobs.NextTry(job.Attempt)
}

func (w *ClearWorker) Work(ctx context.Context, job *river.Job[ClearArgs]) (err error) {
	defer jobs.Recover(&err)
	return w.deployer.clear(ctx, job.Args.ServiceID)
}

// clear does a ClearArgs' work, holding the service's row so no deploy begins meanwhile. What's asked for since settles
// it instead.
func (d *Deployer) clear(ctx context.Context, id uuid.UUID) error {
	svc, err := d.store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	env, t := svc.Environment, targetOf(svc)
	cl, holds, err := d.holding(ctx, env.ClusterID)
	if err != nil || !holds {
		return err
	}
	// It logs in before the transaction, whose own connection is all it has after, as an action on the service does
	return d.within(ctx, cl, env, t, func(c kubernetes.Interface) error {
		var left *uuid.UUID
		err := pgx.BeginFunc(ctx, d.store.pool, func(tx pgx.Tx) error {
			// Locked from the cluster down, as deleting it locks them
			if err := scope.Hold(ctx, tx, cl.ID); err != nil {
				return err
			}
			if err := d.store.lockService(ctx, tx, id); err != nil {
				return err
			}
			_, by, err := unsettled(ctx, tx, id, env.ID)
			if err != nil || by == nil {
				return err
			}
			deleting, cancel := context.WithTimeout(ctx, operateTimeout)
			defer cancel()
			if err := deleteAll(deleting, c, t); err != nil {
				return err
			}
			left = by
			return setAstray(ctx, tx, id, env.ID, false)
		})
		switch {
		case errors.Is(err, ErrNotFound), errors.Is(err, ErrDeleting):
			// Deleting it deletes this too
			return nil
		case err == nil && left != nil:
			ReleaseLogs.Writer(ctx, d.store.pool, *left)(uuid.Nil, runlog.Info, "Velrod deleted what it had applied.")
		}
		return err
	})
}
