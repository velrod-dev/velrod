// Package deletion deletes clusters from Velrod. Asked to, it first undoes what Velrod changed on their nodes, with
// the rollbacks of their setup and then their checks, the last of which deletes the cluster as it finishes.
package deletion

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/velrod-dev/velrod/apps/server/internal/precheck"
	"github.com/velrod-dev/velrod/apps/server/internal/rollback"
	"github.com/velrod-dev/velrod/apps/server/internal/setup"
)

var (
	// ErrClusterNotFound means no cluster has the ID.
	ErrClusterNotFound = errors.New("the cluster doesn't exist")
	// ErrChecking means a check of the cluster's nodes waits or runs.
	ErrChecking = errors.New("the cluster's nodes are being checked")
	// ErrSettingUp means a setup of the cluster waits or runs.
	ErrSettingUp = errors.New("the cluster is being set up")
	// ErrRollingBack means a rollback of the cluster waits or runs, which may be deleting it already.
	ErrRollingBack = errors.New("the cluster is being rolled back")
)

// Store deletes clusters.
type Store struct {
	pool *pgxpool.Pool
	jobs *river.Client[pgx.Tx]
}

// NewStore returns a Store backed by pool, which queues rollbacks with jobs.
func NewStore(pool *pgxpool.Pool, jobs *river.Client[pgx.Tx]) *Store {
	return &Store{pool: pool, jobs: jobs}
}

// Delete deletes the cluster, with its nodes, checks and setups, leaving the nodes as they are. With rollBack, it
// queues the rollback of the cluster's setup instead, or of its checks, undoing their fixes, when it has no setup, and
// returns it; the cluster goes once they're done. With nothing to roll back, it deletes the cluster now, and returns
// no rollback. It returns ErrChecking, ErrSettingUp or ErrRollingBack while something waits or runs on the cluster's
// nodes, and ErrClusterNotFound for an unknown cluster.
func (s *Store) Delete(ctx context.Context, clusterID uuid.UUID, rollBack bool) (*rollback.Rollback, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Locks the cluster, as starting a check, a setup or a rollback does, so none of them can start meanwhile
	if _, err := tx.Exec(ctx, `SELECT 1 FROM clusters WHERE id = $1 FOR UPDATE`, clusterID); err != nil {
		return nil, err
	}
	// In a statement of its own, which sees what committed while the lock waited
	var checked, checking, setUp, settingUp, rollingBack bool
	err = tx.QueryRow(ctx, `SELECT
			EXISTS (SELECT 1 FROM precheck_runs WHERE cluster_id = c.id),
			EXISTS (SELECT 1 FROM precheck_runs WHERE cluster_id = c.id AND status IN ('queued', 'running')),
			EXISTS (SELECT 1 FROM setup_runs WHERE cluster_id = c.id),
			EXISTS (SELECT 1 FROM setup_runs WHERE cluster_id = c.id AND status IN ('queued', 'running')),
			EXISTS (SELECT 1 FROM rollbacks WHERE cluster_id = c.id AND status IN ('queued', 'running'))
		FROM clusters c WHERE c.id = $1`, clusterID).Scan(&checked, &checking, &setUp, &settingUp, &rollingBack)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, ErrClusterNotFound
	case err != nil:
		return nil, err
	case checking:
		return nil, ErrChecking
	case settingUp:
		return nil, ErrSettingUp
	case rollingBack:
		return nil, ErrRollingBack
	}

	var r rollback.Rollback
	switch {
	case !rollBack || !checked && !setUp:
		if _, err := tx.Exec(ctx, `DELETE FROM clusters WHERE id = $1`, clusterID); err != nil {
			return nil, err
		}
		return nil, tx.Commit(ctx)
	case setUp:
		if r, err = rollback.Insert(ctx, tx, clusterID, nil, rollback.StepSetup, false, true); err != nil {
			return nil, err
		}
		_, err = s.jobs.InsertTx(ctx, tx, setup.RollbackArgs{RollbackID: r.ID}, nil)
	default:
		if r, err = rollback.Insert(ctx, tx, clusterID, nil, rollback.StepChecks, true, true); err != nil {
			return nil, err
		}
		_, err = s.jobs.InsertTx(ctx, tx, precheck.RollbackArgs{RollbackID: r.ID}, nil)
	}
	if err != nil {
		return nil, err
	}
	return &r, tx.Commit(ctx)
}
