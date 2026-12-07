// Package deletion deletes clusters, and removes nodes, from Velrod. Asked to, it first undoes what Velrod changed on
// their nodes, with the rollbacks of their setup and then their checks, the last of which deletes the cluster, or
// removes the node, as it finishes.
package deletion

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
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
	// ErrNodeNotFound means no node has the ID.
	ErrNodeNotFound = errors.New("the node doesn't exist")
	// ErrControlPlane means the node is its cluster's control plane, which the cluster can't go without.
	ErrControlPlane = errors.New("the node is the cluster's control plane")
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

// DeleteNode removes a worker from its cluster in Velrod, with its checks and setups, leaving the server as it is. With
// rollBack, it queues the rollback of the node's setup instead, its own or its share of the cluster's, which drains it,
// undoes what setup changed and deletes its Node, then the rollback of its checks, undoing the fixes they ran on it,
// and returns the first; the node goes once they're done. With nothing to roll back, it removes the node now, and
// returns no rollback. Other nodes' runs go on beside it. It returns ErrControlPlane for a control plane, which goes
// only with its cluster, ErrChecking, ErrSettingUp or ErrRollingBack while something waits or runs on the node or its
// whole cluster, and ErrNodeNotFound for an unknown node.
func (s *Store) DeleteNode(ctx context.Context, nodeID uuid.UUID, rollBack bool) (*rollback.Rollback, error) {
	var clusterID uuid.UUID
	var role nodes.Role
	err := s.pool.QueryRow(ctx, `SELECT cluster_id, role FROM nodes WHERE id = $1`, nodeID).Scan(&clusterID, &role)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, ErrNodeNotFound
	case err != nil:
		return nil, err
	case role == nodes.RoleControlPlane:
		return nil, ErrControlPlane
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Locks the cluster, as every start does, so nothing of the cluster's or the node's can start meanwhile
	if _, err := tx.Exec(ctx, `SELECT 1 FROM clusters WHERE id = $1 FOR UPDATE`, clusterID); err != nil {
		return nil, err
	}
	// What the node went through, and what of its own or its whole cluster's waits or runs; other nodes' runs don't count
	var exists, checked, checking, setUp, settingUp, rollingBack bool
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM nodes WHERE id = $2 AND cluster_id = c.id),
			EXISTS (SELECT 1 FROM precheck_runs WHERE cluster_id = c.id AND (node_id IS NULL OR node_id = $2)),
			EXISTS (SELECT 1 FROM precheck_runs WHERE cluster_id = c.id AND (node_id IS NULL OR node_id = $2) AND status IN ('queued', 'running')),
			EXISTS (SELECT 1 FROM setup_stages WHERE node_id = $2),
			EXISTS (SELECT 1 FROM setup_runs WHERE cluster_id = c.id AND (node_id IS NULL OR node_id = $2) AND status IN ('queued', 'running')),
			EXISTS (SELECT 1 FROM rollbacks WHERE cluster_id = c.id AND (node_id IS NULL OR node_id = $2) AND status IN ('queued', 'running'))
		FROM clusters c WHERE c.id = $1`, clusterID, nodeID).Scan(&exists, &checked, &checking, &setUp, &settingUp, &rollingBack)
	switch {
	case errors.Is(err, pgx.ErrNoRows), err == nil && !exists:
		// Gone, with its cluster or on its own, while the lock waited
		return nil, ErrNodeNotFound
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
		if _, err := tx.Exec(ctx, `DELETE FROM nodes WHERE id = $1`, nodeID); err != nil {
			return nil, err
		}
		return nil, tx.Commit(ctx)
	case setUp:
		if r, err = rollback.Insert(ctx, tx, clusterID, &nodeID, rollback.StepSetup, false, true); err != nil {
			return nil, err
		}
		_, err = s.jobs.InsertTx(ctx, tx, setup.RollbackArgs{RollbackID: r.ID}, nil)
	default:
		if r, err = rollback.Insert(ctx, tx, clusterID, &nodeID, rollback.StepChecks, true, true); err != nil {
			return nil, err
		}
		_, err = s.jobs.InsertTx(ctx, tx, precheck.RollbackArgs{RollbackID: r.ID}, nil)
	}
	if err != nil {
		return nil, err
	}
	return &r, tx.Commit(ctx)
}
