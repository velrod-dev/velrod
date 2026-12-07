// Package rollback keeps the rollbacks of a cluster's steps. Each undoes what a step changed on the nodes, then removes
// the step, as if it never ran. The step's own package works its rollbacks; this one records and reads them.
package rollback

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

// Step is the step a rollback undoes.
type Step string

const (
	StepChecks Step = "checks"
	StepSetup  Step = "setup"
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

// Rollback undoes a step on a cluster's nodes, then removes the step.
type Rollback struct {
	ID        uuid.UUID
	ClusterID uuid.UUID
	Step      Step
	// UndoFixes is whether a rollback of the checks undoes the fixes they ran too, rather than keep them
	UndoFixes bool
	// ThenDelete is whether the cluster goes once it's done: a setup's rolls the checks back next, the checks' deletes it
	ThenDelete bool
	Status     Status
	// Error says why a failed rollback failed
	Error string
	// StartedAt and FinishedAt are zero until the rollback gets that far
	CreatedAt, StartedAt, FinishedAt time.Time
}

var (
	// ErrActive means a rollback of the cluster waits or runs already.
	ErrActive = errors.New("the cluster is being rolled back already")
	// ErrNone means the cluster was never rolled back.
	ErrNone = errors.New("the cluster hasn't been rolled back")
	// ErrNotFound means no rollback has the ID.
	ErrNotFound = errors.New("the rollback doesn't exist")
	// ErrGone means the rollback was deleted, with its cluster, before the worker got to it.
	ErrGone = errors.New("the rollback no longer exists")
)

// LogTable holds rollbacks' logs.
const LogTable runlog.Table = "rollback_logs"

const columns = `id, cluster_id, step, undo_fixes, then_delete, status, coalesce(error, ''), created_at, started_at, finished_at`

func scan(row pgx.CollectableRow) (Rollback, error) {
	var r Rollback
	var started, finished *time.Time
	err := row.Scan(&r.ID, &r.ClusterID, &r.Step, &r.UndoFixes, &r.ThenDelete, &r.Status, &r.Error, &r.CreatedAt, &started, &finished)
	if started != nil {
		r.StartedAt = *started
	}
	if finished != nil {
		r.FinishedAt = *finished
	}
	return r, err
}

// Insert queues a rollback of the step in tx, which the caller has locked the cluster in, or returns ErrActive while
// any rollback of the cluster waits or runs, its own or one node's.
func Insert(ctx context.Context, tx pgx.Tx, clusterID uuid.UUID, step Step, undoFixes, thenDelete bool) (Rollback, error) {
	var active bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM rollbacks WHERE cluster_id = $1 AND status IN ('queued', 'running'))`,
		clusterID).Scan(&active); err != nil {
		return Rollback{}, err
	}
	if active {
		return Rollback{}, ErrActive
	}
	rows, _ := tx.Query(ctx, `INSERT INTO rollbacks (cluster_id, step, undo_fixes, then_delete) VALUES ($1, $2, $3, $4) RETURNING `+columns,
		clusterID, step, undoFixes, thenDelete)
	r, err := pgx.CollectExactlyOneRow(rows, scan)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.ConstraintName == "rollbacks_one_active" {
		return Rollback{}, ErrActive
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

// Latest returns the cluster's most recent rollback, or ErrNone.
func (s *Store) Latest(ctx context.Context, clusterID uuid.UUID) (Rollback, error) {
	rows, _ := s.pool.Query(ctx, `SELECT `+columns+` FROM rollbacks WHERE cluster_id = $1 AND node_id IS NULL
		ORDER BY created_at DESC, id DESC LIMIT 1`, clusterID)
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
