// Package scope says what a check, setup or rollback covers, a whole cluster or one node of it, and what stands in the
// way of starting one. Every start locks its cluster first, so starts of the same cluster take turns.
package scope

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Scope is what a run covers: the whole cluster, or with Node, that one node of it. A node's runs go side by side with
// other nodes', but not with the whole cluster's, nor with other runs of its own.
type Scope struct {
	Cluster uuid.UUID
	Node    *uuid.UUID
}

// Args are the scope's arguments to Sees and Own: $1 the cluster, and $2 the node, or NULL.
func (s Scope) Args() []any { return []any{s.Cluster, s.Node} }

// Sees is the condition on a run table's rows that bear on a run of the scope: for a cluster, all of its runs, its
// nodes' included; for a node, the whole cluster's and the node's own.
const Sees = `cluster_id = $1 AND ($2::uuid IS NULL OR node_id IS NULL OR node_id = $2)`

// Own is the condition on a run table's rows that are the scope's: for a cluster, all of its runs; for a node, its own.
const Own = `cluster_id = $1 AND ($2::uuid IS NULL OR node_id = $2)`

// SetUp is SQL that's true once a setup reached what the scope covers: for a cluster, any setup of it; for a node, one
// with a stage of the node, its own or the cluster's.
const SetUp = `EXISTS (SELECT 1 FROM setup_runs r WHERE r.cluster_id = $1
	AND ($2::uuid IS NULL OR EXISTS (SELECT 1 FROM setup_stages st WHERE st.run_id = r.id AND st.node_id = $2)))`

// Connected is SQL that's true when what the scope covers was set up by someone else, and in its cluster when Velrod
// connected it: for a cluster, a connected one; for a node, one it had then. Velrod neither checks nor sets them up,
// and unlike SetUp, has nothing of its own to undo on them.
const Connected = `EXISTS (SELECT 1 FROM nodes WHERE cluster_id = $1 AND ($2::uuid IS NULL OR id = $2) AND connected)`

var (
	ErrClusterNotFound = errors.New("the cluster doesn't exist")
	ErrNodeNotFound    = errors.New("the node doesn't exist")
	// ErrChecking, ErrSettingUp, ErrUpgrading, ErrOpening and ErrRollingBack mean a run of that kind waits or runs, which another
	// can't start beside
	ErrChecking    = errors.New("the nodes are being checked")
	ErrSettingUp   = errors.New("the nodes are being set up")
	ErrUpgrading   = errors.New("the cluster is being upgraded")
	ErrOpening     = errors.New("public traffic is being brought into the cluster")
	ErrRollingBack = errors.New("the nodes are being rolled back")
	// ErrDeploying means a service on the cluster is being deployed, which an upgrade or its rollback can't start beside
	ErrDeploying = errors.New("a service on the cluster is being deployed")
	// ErrOnlyWayIn means public traffic comes into the cluster through the node alone, which can't leave while it does
	ErrOnlyWayIn = errors.New("public traffic comes into the cluster through the node alone")
	// ErrConnected means what the scope covers is Connected: Velrod neither checks it nor sets it up
	ErrConnected = errors.New("someone else set it up, and Velrod connected it")
)

// Busy is what of a scope's waits or runs, of the runs Sees takes in.
type Busy struct{ Checking, SettingUp, Upgrading, Opening, RollingBack bool }

// Err is what stands in the way of starting another run, or nil when nothing does.
func (b Busy) Err() error {
	switch {
	case b.Checking:
		return ErrChecking
	case b.SettingUp:
		return ErrSettingUp
	case b.Upgrading:
		return ErrUpgrading
	case b.Opening:
		return ErrOpening
	case b.RollingBack:
		return ErrRollingBack
	}
	return nil
}

// LockCluster locks the cluster in tx, as every start does, and returns its scope and what of it waits or runs, or
// ErrClusterNotFound.
func LockCluster(ctx context.Context, tx pgx.Tx, clusterID uuid.UUID) (Scope, Busy, error) {
	s := Scope{Cluster: clusterID}
	busy, err := Lock(ctx, tx, s)
	return s, busy, err
}

// LockNode locks the node's cluster in tx, as every start does, and returns the node's scope and what of it waits or
// runs, or ErrNodeNotFound.
func LockNode(ctx context.Context, tx pgx.Tx, nodeID uuid.UUID) (Scope, Busy, error) {
	s := Scope{Node: &nodeID}
	err := tx.QueryRow(ctx, `SELECT cluster_id FROM nodes WHERE id = $1`, nodeID).Scan(&s.Cluster)
	if errors.Is(err, pgx.ErrNoRows) {
		return Scope{}, Busy{}, ErrNodeNotFound
	}
	if err != nil {
		return Scope{}, Busy{}, err
	}
	busy, err := Lock(ctx, tx, s)
	return s, busy, err
}

// Lock locks the scope's cluster in tx, so nothing of the cluster's can start until tx ends, and returns what of the
// scope waits or runs. It returns ErrClusterNotFound or ErrNodeNotFound for one that doesn't exist, or was deleted
// while the lock waited.
func Lock(ctx context.Context, tx pgx.Tx, s Scope) (Busy, error) {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM clusters WHERE id = $1 FOR UPDATE`, s.Cluster); err != nil {
		return Busy{}, err
	}
	active := func(table, also string) string {
		return `EXISTS (SELECT 1 FROM ` + table + ` WHERE ` + Sees + also + ` AND status IN ('queued', 'running'))`
	}
	// In a statement of its own, which sees what committed while the lock waited
	var exists bool
	var b Busy
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM clusters WHERE id = $1)
			AND ($2::uuid IS NULL OR EXISTS (SELECT 1 FROM nodes WHERE id = $2 AND cluster_id = $1)), `+
		active("precheck_runs", "")+`, `+active("setup_runs", ` AND kind = 'setup'`)+`, `+
		active("setup_runs", ` AND kind = 'upgrade'`)+`, `+active("setup_runs", ` AND kind = 'gateway'`)+`, `+active("rollbacks", ""), s.Args()...).
		Scan(&exists, &b.Checking, &b.SettingUp, &b.Upgrading, &b.Opening, &b.RollingBack)
	switch {
	case err != nil:
		return Busy{}, err
	case !exists && s.Node != nil:
		return Busy{}, ErrNodeNotFound
	case !exists:
		return Busy{}, ErrClusterNotFound
	}
	return b, nil
}

// Querier is a pool or a transaction.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Hold returns ErrUpgrading or ErrRollingBack while the whole cluster is being upgraded or rolled back, for what changes
// the services on it, which either would undo or stop part way. Taking public traffic out leaves them as they are. In a transaction, it holds both off until that ends.
func Hold(ctx context.Context, q Querier, clusterID uuid.UUID) error {
	// In a statement of its own, so the next sees what committed while the lock waited
	var locked int
	if err := q.QueryRow(ctx, `SELECT 1 FROM clusters WHERE id = $1 FOR SHARE`, clusterID).Scan(&locked); errors.Is(err, pgx.ErrNoRows) {
		return ErrClusterNotFound
	} else if err != nil {
		return err
	}
	var b Busy
	if err := q.QueryRow(ctx, `SELECT
			EXISTS (SELECT 1 FROM setup_runs WHERE cluster_id = $1 AND kind = 'upgrade' AND status IN ('queued', 'running')),
			EXISTS (SELECT 1 FROM rollbacks WHERE cluster_id = $1 AND node_id IS NULL AND step <> 'gateway' AND status IN ('queued', 'running'))`, clusterID).
		Scan(&b.Upgrading, &b.RollingBack); err != nil {
		return err
	}
	return b.Err()
}

// Deploying returns ErrDeploying while a service on the cluster is being deployed, for an upgrade or its rollback, which
// have the cluster locked, so no other deploy begins.
func Deploying(ctx context.Context, tx pgx.Tx, clusterID uuid.UUID) error {
	var deploying bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM releases r JOIN environments e ON e.id = r.environment_id
		WHERE e.cluster_id = $1 AND r.status = 'deploying')`, clusterID).Scan(&deploying); err != nil {
		return err
	}
	if deploying {
		return ErrDeploying
	}
	return nil
}

// Leaving returns ErrOnlyWayIn when the scope is a node that public traffic comes into its cluster through alone, for
// what takes it out of the cluster. A node being taken out already, or left part way, is no way in.
func (s Scope) Leaving(ctx context.Context, tx pgx.Tx) error {
	var alone bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_nodes WHERE cluster_id = $1 AND node_id = $2)
		AND NOT EXISTS (SELECT 1 FROM gateway_nodes g WHERE g.cluster_id = $1 AND g.node_id <> $2
			AND NOT EXISTS (SELECT 1 FROM rollbacks b WHERE b.node_id = g.node_id AND b.step = 'setup'
				AND NOT EXISTS (SELECT 1 FROM setup_runs r WHERE r.node_id = g.node_id AND r.status = 'done' AND r.created_at > b.created_at)))`,
		s.Args()...).Scan(&alone); err != nil {
		return err
	}
	if alone {
		return ErrOnlyWayIn
	}
	return nil
}

// Delete deletes what the scope covers, the cluster or the node, with all that's theirs, in tx.
func (s Scope) Delete(ctx context.Context, tx pgx.Tx) error {
	if s.Node != nil {
		_, err := tx.Exec(ctx, `DELETE FROM nodes WHERE id = $1`, *s.Node)
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM clusters WHERE id = $1`, s.Cluster)
	return err
}
