// Package scope says what a check, setup or rollback covers, a whole cluster or one node of it, and what stands in the
// way of starting one. Every start locks its cluster first, so starts of the same cluster take turns.
package scope

import (
	"context"
	"errors"
	"fmt"
	"slices"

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
	// ErrChecking, ErrSettingUp, ErrUpgrading, ErrChangingGateway, ErrRenewing and ErrRollingBack mean a run of that kind
	// waits or runs, which another can't start beside
	ErrChecking        = errors.New("the nodes are being checked")
	ErrSettingUp       = errors.New("the nodes are being set up")
	ErrUpgrading       = errors.New("the cluster is being upgraded")
	ErrChangingGateway = errors.New("how public traffic comes into the cluster is being changed")
	ErrRenewing        = errors.New("the cluster's certificates are being renewed")
	ErrRollingBack     = errors.New("the nodes are being rolled back")
	// ErrDeploying means a service on the cluster is being deployed, which what Hold holds for can't start beside
	ErrDeploying = errors.New("a service on the cluster is being deployed")
	// ErrConnected means what the scope covers is Connected: Velrod neither checks it nor sets it up
	ErrConnected = errors.New("someone else set it up, and Velrod connected it")
)

// runs are the kinds of run on a cluster, its checks, those of setup_runs and rollbacks, with the error each stands in the
// way with, the first to say so first. One that holds would undo or stop part way what changes the cluster's services.
var runs = []struct {
	kind  string
	err   error
	holds bool
}{
	{"checks", ErrChecking, false},
	{"setup", ErrSettingUp, false},
	{"upgrade", ErrUpgrading, true},
	{"gateway", ErrChangingGateway, false},
	{"certificates", ErrRenewing, true},
	{"rollback", ErrRollingBack, true},
}

// Busy is what waits or runs, as the errors that say so, in the order they're told.
type Busy []error

// Err is what stands in the way of starting another run, or nil when nothing does.
func (b Busy) Err() error {
	if len(b) == 0 {
		return nil
	}
	return b[0]
}

// Except is what else waits or runs than err says.
func (b Busy) Except(err error) Busy {
	return slices.DeleteFunc(slices.Clone(b), func(e error) bool { return e == err })
}

// busyWith reads what waits or runs of the runs where says, a condition on every run table's rows. A kind of run that runs
// lacks is an error, rather than one that others start beside.
func busyWith(ctx context.Context, q Querier, where string, args ...any) (Busy, error) {
	active := func(kind, table string) string {
		return `SELECT ` + kind + ` FROM ` + table + ` WHERE ` + where + ` AND status IN ('queued', 'running')`
	}
	var kinds []string
	if err := q.QueryRow(ctx, `SELECT ARRAY(`+active(`'checks'`, "precheck_runs")+` UNION `+active("kind", "setup_runs")+` UNION `+
		active(`'rollback'`, "rollbacks")+`)`, args...).Scan(&kinds); err != nil {
		return nil, err
	}
	var busy Busy
	for _, r := range runs {
		if slices.Contains(kinds, r.kind) {
			busy = append(busy, r.err)
		}
	}
	if len(busy) < len(kinds) {
		return nil, fmt.Errorf("a run of a kind scope doesn't know is under way, among %q", kinds)
	}
	return busy, nil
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
		return Scope{}, nil, ErrNodeNotFound
	}
	if err != nil {
		return Scope{}, nil, err
	}
	busy, err := Lock(ctx, tx, s)
	return s, busy, err
}

// Lock locks the scope's cluster in tx, so nothing of the cluster's can start until tx ends, and returns what of the
// scope waits or runs. It returns ErrClusterNotFound or ErrNodeNotFound for one that doesn't exist, or was deleted
// while the lock waited.
func Lock(ctx context.Context, tx pgx.Tx, s Scope) (Busy, error) {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM clusters WHERE id = $1 FOR UPDATE`, s.Cluster); err != nil {
		return nil, err
	}
	// In statements of their own, which see what committed while the lock waited
	var exists bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM clusters WHERE id = $1)
			AND ($2::uuid IS NULL OR EXISTS (SELECT 1 FROM nodes WHERE id = $2 AND cluster_id = $1))`, s.Args()...).Scan(&exists)
	switch {
	case err != nil:
		return nil, err
	case !exists && s.Node != nil:
		return nil, ErrNodeNotFound
	case !exists:
		return nil, ErrClusterNotFound
	}
	return busyWith(ctx, tx, Sees, s.Args()...)
}

// Querier is a pool or a transaction.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Hold returns the error of a run of the whole cluster that holds its services, such as an upgrade, while one waits or
// runs, for what changes them. In a transaction, it holds those runs off until that ends.
func Hold(ctx context.Context, q Querier, clusterID uuid.UUID) error {
	// In a statement of its own, so the next sees what committed while the lock waited
	var locked int
	if err := q.QueryRow(ctx, `SELECT 1 FROM clusters WHERE id = $1 FOR SHARE`, clusterID).Scan(&locked); errors.Is(err, pgx.ErrNoRows) {
		return ErrClusterNotFound
	} else if err != nil {
		return err
	}
	busy, err := busyWith(ctx, q, `cluster_id = $1 AND node_id IS NULL`, clusterID)
	if err != nil {
		return err
	}
	return slices.DeleteFunc(busy, func(err error) bool { return !Held(err) }).Err()
}

// Held reports whether err is Hold's while the cluster's services are held, which ends on its own, for what then waits.
func Held(err error) bool {
	for _, r := range runs {
		if r.holds && errors.Is(err, r.err) {
			return true
		}
	}
	return false
}

// Deploying returns ErrDeploying while a service on the cluster is being deployed, for the runs Hold holds for, which have
// the cluster locked as they start, so no other deploy begins.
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

// Delete deletes what the scope covers, the cluster or the node, with all that's theirs, in tx.
func (s Scope) Delete(ctx context.Context, tx pgx.Tx) error {
	if s.Node != nil {
		_, err := tx.Exec(ctx, `DELETE FROM nodes WHERE id = $1`, *s.Node)
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM clusters WHERE id = $1`, s.Cluster)
	return err
}
