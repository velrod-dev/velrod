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
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
	"github.com/velrod-dev/velrod/apps/server/internal/setup"
	"github.com/velrod-dev/velrod/apps/server/internal/volumes"
)

var (
	// ErrClusterNotFound means no cluster has the ID.
	ErrClusterNotFound = scope.ErrClusterNotFound
	// ErrNodeNotFound means no node has the ID.
	ErrNodeNotFound = scope.ErrNodeNotFound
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
// no rollback. It returns ErrClusterNotFound for an unknown cluster, and scope.ErrChecking, ErrSettingUp or
// ErrRollingBack while anything of the cluster's waits or runs.
func (s *Store) Delete(ctx context.Context, clusterID uuid.UUID, rollBack bool) (*rollback.Rollback, error) {
	return s.delete(ctx, rollBack, func(tx pgx.Tx) (scope.Scope, scope.Busy, error) { return scope.LockCluster(ctx, tx, clusterID) })
}

// DeleteNode removes a worker from its cluster in Velrod, with its checks and setups, leaving the server as it is. With
// rollBack, it queues the rollback of the node's setup instead, its own or its share of the cluster's, which drains it,
// undoes what setup changed and deletes its Node, then the rollback of its checks, undoing the fixes they ran on it,
// and returns the first; the node goes once they're done. With nothing to roll back, it removes the node now, and
// returns no rollback. Other nodes' runs go on beside it. It returns ErrControlPlane for a control plane, which goes
// only with its cluster, ErrNodeNotFound for an unknown node, a *volumes.HeldError for one that holds volumes, and
// scope.ErrChecking, ErrSettingUp or ErrRollingBack while something waits or runs on the node or its whole cluster.
func (s *Store) DeleteNode(ctx context.Context, nodeID uuid.UUID, rollBack bool) (*rollback.Rollback, error) {
	var role nodes.Role
	err := s.pool.QueryRow(ctx, `SELECT role FROM nodes WHERE id = $1`, nodeID).Scan(&role)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, ErrNodeNotFound
	case err != nil:
		return nil, err
	case role == nodes.RoleControlPlane:
		return nil, ErrControlPlane
	}
	return s.delete(ctx, rollBack, func(tx pgx.Tx) (scope.Scope, scope.Busy, error) { return scope.LockNode(ctx, tx, nodeID) })
}

// delete deletes what the scope lock locks covers, now, or with rollBack, once the rollbacks it queues are done: of its
// setup, when one reached it, else of its checks, when there are any.
func (s *Store) delete(ctx context.Context, rollBack bool, lock func(pgx.Tx) (scope.Scope, scope.Busy, error)) (*rollback.Rollback, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	sc, busy, err := lock(tx)
	if err != nil {
		return nil, err
	}
	if err := busy.Err(); err != nil {
		return nil, err
	}
	// Without a rollback, a cluster runs on, with every node it has
	if sc.Node != nil || rollBack {
		if err := volumes.Leave(ctx, tx, sc); err != nil {
			return nil, err
		}
	}
	if err := setup.LeaveGateway(ctx, tx, sc); err != nil {
		return nil, err
	}
	var checked, setUp, connected bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM precheck_runs WHERE `+scope.Sees+`), `+scope.SetUp+`, `+scope.Connected, sc.Args()...).
		Scan(&checked, &setUp, &connected); err != nil {
		return nil, err
	}
	// A worker a connected cluster came with leaves it through its setup's rollback, as kubeadm removes a node; the
	// cluster keeps the nodes it came with
	setUp = setUp || connected && sc.Node != nil

	var r rollback.Rollback
	switch {
	case !rollBack || !checked && !setUp:
		if err := sc.Delete(ctx, tx); err != nil {
			return nil, err
		}
		return nil, tx.Commit(ctx)
	case setUp:
		if r, err = rollback.Insert(ctx, tx, sc, rollback.StepSetup, false, true); err != nil {
			return nil, err
		}
		_, err = s.jobs.InsertTx(ctx, tx, setup.RollbackArgs{RollbackID: r.ID}, nil)
	default:
		if r, err = rollback.Insert(ctx, tx, sc, rollback.StepChecks, true, true); err != nil {
			return nil, err
		}
		_, err = s.jobs.InsertTx(ctx, tx, precheck.RollbackArgs{RollbackID: r.ID}, nil)
	}
	if err != nil {
		return nil, err
	}
	return &r, tx.Commit(ctx)
}
