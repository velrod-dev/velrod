package services

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/velrod-dev/velrod/apps/server/internal/domains"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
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
// it instead, as deleting the service or its project does.
func (d *Deployer) clear(ctx context.Context, id uuid.UUID) error {
	svc, err := d.store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) || err == nil && svc.Deleting {
		return nil
	}
	if err != nil {
		return err
	}
	env, t := svc.Environment, targetOf(svc)
	cl, holds, err := d.holding(ctx, env.ClusterID)
	if err != nil {
		return err
	}
	// It logs in before the transaction, whose own connection is all it has after, as an action on the service does
	var conn *kube.Conn
	if holds {
		if conn, err = d.enter(ctx, cl, env, t); err != nil {
			return err
		}
	}
	if conn != nil {
		defer conn.Close()
	}
	var left *uuid.UUID
	err = pgx.BeginFunc(ctx, d.store.pool, func(tx pgx.Tx) error {
		// Locked from the cluster down, as deleting it locks them
		if err := scope.Hold(ctx, tx, env.ClusterID); err != nil {
			return err
		}
		if err := d.store.lockService(ctx, tx, id); err != nil {
			return err
		}
		if _, left, err = unsettled(ctx, tx, id, env.ID); err != nil || left == nil {
			return err
		}
		if conn != nil {
			deleting, cancel := context.WithTimeout(ctx, operateTimeout)
			defer cancel()
			if err := deleteAll(deleting, conn.Clients, t); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE service_settings SET main_port = NULL WHERE service_id = $1 AND environment_id = $2`, id, env.ID); err != nil {
			return err
		}
		if err := domains.Soon(ctx, tx, env.ClusterID); err != nil {
			return err
		}
		return setAstray(ctx, tx, id, env.ID, false)
	})
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrDeleting):
		return nil
	case err == nil && left != nil:
		ReleaseLogs.Writer(ctx, d.store.pool, *left)(uuid.Nil, runlog.Info, "What it had applied is deleted.")
	}
	return err
}
