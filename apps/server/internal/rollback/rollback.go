// Package rollback keeps the rollbacks of a cluster's steps, or of one node's, as when a worker joins a cluster that's
// set up. Each undoes what a step changed on the nodes, then removes the step, as if it never ran. The step's own
// package works its rollbacks; this one records and reads them.
package rollback

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

// Step is the step a rollback undoes.
type Step string

const (
	StepChecks Step = "checks"
	StepSetup  Step = "setup"
	// StepUpgrade restores the cluster's latest upgrade's backup, which removes the upgrade
	StepUpgrade Step = "upgrade"
	// StepGateway takes public traffic, and what Velrod put in the cluster for it, out again
	StepGateway Step = "gateway"
)

// Status is where a rollback is.
type Status string

const (
	Queued  Status = "queued"
	Running Status = "running"
	Done    Status = "done"
	// Failed means it couldn't undo everything on a node, or couldn't run at all
	Failed Status = "failed"
)

// Rollback undoes a step on a cluster's nodes, or on one of them, then removes the step.
type Rollback struct {
	ID        uuid.UUID
	ClusterID uuid.UUID
	// NodeID is the node whose own step it rolls back, as for a worker joining a cluster that's set up; nil for the
	// whole cluster's
	NodeID *uuid.UUID
	Step   Step
	// UndoFixes is whether a rollback of the checks undoes the fixes they ran too, rather than keep them
	UndoFixes bool
	// ThenDelete is whether the cluster goes once it's done: a setup's rolls the checks back next, the checks' deletes it
	ThenDelete bool
	Status     Status
	// Error says why a failed rollback failed
	Error string
	// StartedAt and FinishedAt are zero until the rollback gets that far
	CreatedAt, StartedAt, FinishedAt time.Time
	// RequestedBy is who asked for it, or for the rollback it goes on from, or no one for one from before Velrod
	// recorded it
	RequestedBy actor.Actor
}

var (
	// ErrNone means the cluster, or the node, was never rolled back.
	ErrNone = errors.New("the cluster hasn't been rolled back")
	// ErrNotFound means no rollback has the ID.
	ErrNotFound = errors.New("the rollback doesn't exist")
	// ErrNodeNotFound means the node doesn't exist.
	ErrNodeNotFound = scope.ErrNodeNotFound
	// ErrGone means the rollback was deleted, with its cluster, before the worker got to it.
	ErrGone = errors.New("the rollback no longer exists")
)

// LogTable holds rollbacks' logs.
const LogTable runlog.Table = "rollback_logs"

const columns = `id, cluster_id, node_id, step, undo_fixes, then_delete, status, coalesce(error, ''), created_at, started_at, finished_at,
	requested_by, coalesce(requested_by_name, '')`

func scan(row pgx.CollectableRow) (Rollback, error) {
	var r Rollback
	var started, finished *time.Time
	err := row.Scan(&r.ID, &r.ClusterID, &r.NodeID, &r.Step, &r.UndoFixes, &r.ThenDelete, &r.Status, &r.Error, &r.CreatedAt, &started, &finished,
		&r.RequestedBy.ID, &r.RequestedBy.Name)
	if started != nil {
		r.StartedAt = *started
	}
	if finished != nil {
		r.FinishedAt = *finished
	}
	return r, err
}

// Scope is what the rollback covers: its cluster, or one node of it.
func (r Rollback) Scope() scope.Scope { return scope.Scope{Cluster: r.ClusterID, Node: r.NodeID} }

// Insert queues a rollback of the step of what s covers, in tx, which the caller has locked the cluster in, for whoever
// ctx acts for. It returns scope.ErrRollingBack while a rollback s sees waits or runs, which the indexes alone don't
// catch across scopes.
func Insert(ctx context.Context, tx pgx.Tx, s scope.Scope, step Step, undoFixes, thenDelete bool) (Rollback, error) {
	var active bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM rollbacks WHERE `+scope.Sees+` AND status IN ('queued', 'running'))`, s.Args()...).
		Scan(&active); err != nil {
		return Rollback{}, err
	}
	if active {
		return Rollback{}, scope.ErrRollingBack
	}
	by := actor.From(ctx)
	// An account removed by now, as while the rollback before this one ran, records no ID, and keeps its name
	rows, _ := tx.Query(ctx, `INSERT INTO rollbacks (cluster_id, node_id, step, undo_fixes, then_delete, requested_by, requested_by_name)
		VALUES ($1, $2, $3, $4, $5, (SELECT id FROM users WHERE id = $6), NULLIF($7, '')) RETURNING `+columns, s.Cluster, s.Node, step, undoFixes, thenDelete, by.ID, by.Name)
	r, err := pgx.CollectExactlyOneRow(rows, scan)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && (pgErr.ConstraintName == "rollbacks_one_active" || pgErr.ConstraintName == "rollbacks_one_active_per_node") {
		return Rollback{}, scope.ErrRollingBack
	}
	return r, err
}

// Store reads rollbacks and their logs.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore returns a Store backed by pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// Latest returns the most recent rollback of the whole cluster, or ErrNone.
func (s *Store) Latest(ctx context.Context, clusterID uuid.UUID) (Rollback, error) {
	return s.latest(ctx, `cluster_id = $1 AND node_id IS NULL`, clusterID)
}

// LatestNode returns the most recent rollback of the node's own steps, ErrNone if there's none, or ErrNodeNotFound
// for an unknown node.
func (s *Store) LatestNode(ctx context.Context, nodeID uuid.UUID) (Rollback, error) {
	r, err := s.latest(ctx, `node_id = $1`, nodeID)
	if errors.Is(err, ErrNone) {
		var exists bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM nodes WHERE id = $1)`, nodeID).Scan(&exists); err != nil {
			return Rollback{}, err
		} else if !exists {
			return Rollback{}, ErrNodeNotFound
		}
	}
	return r, err
}

func (s *Store) latest(ctx context.Context, where string, id uuid.UUID) (Rollback, error) {
	rows, _ := s.pool.Query(ctx, `SELECT `+columns+` FROM rollbacks WHERE `+where+` ORDER BY created_at DESC, id DESC LIMIT 1`, id)
	r, err := pgx.CollectExactlyOneRow(rows, scan)
	if errors.Is(err, pgx.ErrNoRows) {
		return Rollback{}, ErrNone
	}
	return r, err
}

// Status returns where the rollback is, or ErrNotFound.
func (s *Store) Status(ctx context.Context, id uuid.UUID) (Status, error) {
	var status Status
	err := s.pool.QueryRow(ctx, `SELECT status FROM rollbacks WHERE id = $1`, id).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return status, err
}

// Logs returns up to limit lines of the rollback's log, oldest first, starting after the line with ID after.
func (s *Store) Logs(ctx context.Context, id uuid.UUID, after int64, limit int) ([]runlog.Line, error) {
	return LogTable.Read(ctx, s.pool, id, after, limit)
}

// Begin marks the rollback as running and returns it, or ErrGone.
func Begin(ctx context.Context, pool *pgxpool.Pool, id uuid.UUID) (Rollback, error) {
	rows, _ := pool.Query(ctx, `UPDATE rollbacks SET status = 'running', started_at = coalesce(started_at, now()) WHERE id = $1 RETURNING `+columns, id)
	r, err := pgx.CollectExactlyOneRow(rows, scan)
	if errors.Is(err, pgx.ErrNoRows) {
		return Rollback{}, ErrGone
	}
	return r, err
}

// Finish marks the rollback done, or failed with failure, in tx.
func Finish(ctx context.Context, tx pgx.Tx, id uuid.UUID, failure string) error {
	status, errText := Done, (*string)(nil)
	if failure != "" {
		status, errText = Failed, &failure
	}
	_, err := tx.Exec(ctx, `UPDATE rollbacks SET status = $2, error = $3, finished_at = now() WHERE id = $1`, id, status, errText)
	return err
}

// Fail marks the rollback failed, with what stopped it.
func Fail(ctx context.Context, pool *pgxpool.Pool, id uuid.UUID, message string) error {
	_, err := pool.Exec(ctx, `UPDATE rollbacks SET status = 'failed', error = $2, finished_at = now() WHERE id = $1`, id, message)
	return err
}
