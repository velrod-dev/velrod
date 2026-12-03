package precheck

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/darseen/velrod/apps/server/internal/nodes"
)

// RunStatus is where a run of the checks is.
type RunStatus string

const (
	RunQueued  RunStatus = "queued"
	RunRunning RunStatus = "running"
	RunDone    RunStatus = "done"
	// RunFailed means the run couldn't check the nodes at all, as when Velrod's SSH key can't be read
	RunFailed RunStatus = "failed"
)

// Run is one pass of the checks over a cluster's nodes.
type Run struct {
	ID        uuid.UUID
	ClusterID uuid.UUID
	Status    RunStatus
	// Error says why a failed run couldn't check the nodes
	Error string
	// StartedAt and FinishedAt are zero until the run gets that far
	CreatedAt, StartedAt, FinishedAt time.Time
	// Nodes holds each node's results once the run is done, control planes first
	Nodes []NodeResults
}

// NodeResults are the results of one node, in the order the checks ran.
type NodeResults struct {
	NodeID  uuid.UUID
	Results []Result
}

var (
	// ErrRunning means the cluster already has a run waiting or in progress.
	ErrRunning = errors.New("the cluster's nodes are being checked already")
	// ErrClusterNotFound means the cluster doesn't exist.
	ErrClusterNotFound = errors.New("the cluster doesn't exist")
	// ErrNoRun means the cluster's nodes haven't been checked yet.
	ErrNoRun = errors.New("the cluster's nodes haven't been checked yet")
	// errRunGone means the run was deleted, with its cluster, before the worker got to it
	errRunGone = errors.New("the run no longer exists")
)

// Store keeps runs and their results in Postgres.
type Store struct {
	pool *pgxpool.Pool
	jobs *river.Client[pgx.Tx]
}

// NewStore returns a Store backed by pool. Start enqueues runs with jobs, which may be nil for a
// store that only the worker uses.
func NewStore(pool *pgxpool.Pool, jobs *river.Client[pgx.Tx]) *Store {
	return &Store{pool: pool, jobs: jobs}
}

const runColumns = `id, cluster_id, status, coalesce(error, ''), created_at, started_at, finished_at`

func scanRun(row pgx.CollectableRow) (Run, error) {
	var r Run
	var started, finished *time.Time
	err := row.Scan(&r.ID, &r.ClusterID, &r.Status, &r.Error, &r.CreatedAt, &started, &finished)
	if started != nil {
		r.StartedAt = *started
	}
	if finished != nil {
		r.FinishedAt = *finished
	}
	return r, err
}

// Start queues a run of the checks on the cluster's nodes. It returns ErrRunning if one is
// waiting or in progress already, and ErrClusterNotFound for an unknown cluster.
func (s *Store) Start(ctx context.Context, clusterID uuid.UUID) (Run, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Run{}, err
	}
	// A no-op once committed
	defer func() { _ = tx.Rollback(ctx) }()

	rows, _ := tx.Query(ctx, `INSERT INTO precheck_runs (cluster_id) VALUES ($1) RETURNING `+runColumns, clusterID)
	run, err := pgx.CollectExactlyOneRow(rows, scanRun)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		switch pgErr.ConstraintName {
		case "precheck_runs_one_active":
			return Run{}, ErrRunning
		case "precheck_runs_cluster_id_fkey":
			return Run{}, ErrClusterNotFound
		}
	}
	if err != nil {
		return Run{}, err
	}
	// In the same transaction, so a run is never left without the job that works it
	if _, err := s.jobs.InsertTx(ctx, tx, Args{RunID: run.ID}, nil); err != nil {
		return Run{}, err
	}
	return run, tx.Commit(ctx)
}

// Latest returns the cluster's most recent run with its results, or ErrNoRun.
func (s *Store) Latest(ctx context.Context, clusterID uuid.UUID) (Run, error) {
	rows, _ := s.pool.Query(ctx, `SELECT `+runColumns+` FROM precheck_runs WHERE cluster_id = $1
		ORDER BY created_at DESC, id DESC LIMIT 1`, clusterID)
	run, err := pgx.CollectExactlyOneRow(rows, scanRun)
	if errors.Is(err, pgx.ErrNoRows) {
		return Run{}, ErrNoRun
	}
	if err != nil {
		return Run{}, err
	}

	rows, _ = s.pool.Query(ctx, `SELECT r.node_id, r.check_id, r.title, r.status, r.message
		FROM precheck_results r JOIN nodes n ON n.id = r.node_id
		WHERE r.run_id = $1 ORDER BY n.role = 'worker', n.created_at, n.id, r.position`, run.ID)
	var nodeID uuid.UUID
	var r Result
	_, err = pgx.ForEachRow(rows, []any{&nodeID, &r.Check, &r.Title, &r.Status, &r.Message}, func() error {
		if len(run.Nodes) == 0 || run.Nodes[len(run.Nodes)-1].NodeID != nodeID {
			run.Nodes = append(run.Nodes, NodeResults{NodeID: nodeID})
		}
		last := &run.Nodes[len(run.Nodes)-1]
		last.Results = append(last.Results, r)
		return nil
	})
	return run, err
}

// begin marks the run as running and returns its cluster, or errRunGone.
func (s *Store) begin(ctx context.Context, runID uuid.UUID) (uuid.UUID, error) {
	var clusterID uuid.UUID
	err := s.pool.QueryRow(ctx, `UPDATE precheck_runs SET status = 'running', started_at = now()
		WHERE id = $1 RETURNING cluster_id`, runID).Scan(&clusterID)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, errRunGone
	}
	return clusterID, err
}

// finish stores the reports, records the host keys of nodes logged in to for the first time, marks
// the run done and completes its job, all in one transaction.
func (s *Store) finish(ctx context.Context, job *river.Job[Args], reports []NodeReport) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var nodeIDs []uuid.UUID
	var positions []int32
	var checkIDs, titles, statuses, messages []string
	for _, report := range reports {
		for i, r := range report.Results {
			nodeIDs = append(nodeIDs, report.NodeID)
			positions = append(positions, int32(i))
			checkIDs, titles = append(checkIDs, r.Check), append(titles, r.Title)
			statuses, messages = append(statuses, string(r.Status)), append(messages, r.Message)
		}
		if report.HostKey != nil {
			if err := nodes.RecordHostKey(ctx, tx, report.NodeID, report.HostKey); err != nil {
				return err
			}
		}
	}
	// Joined with nodes, so a node deleted during the run is left out instead of failing the insert
	if _, err := tx.Exec(ctx, `INSERT INTO precheck_results (run_id, node_id, position, check_id, title, status, message)
		SELECT $1, r.node_id, r.position, r.check_id, r.title, r.status, r.message
		FROM unnest($2::uuid[], $3::int[], $4::text[], $5::text[], $6::text[], $7::text[])
			AS r (node_id, position, check_id, title, status, message)
		JOIN nodes n ON n.id = r.node_id`,
		job.Args.RunID, nodeIDs, positions, checkIDs, titles, statuses, messages); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE precheck_runs SET status = 'done', finished_at = now() WHERE id = $1`, job.Args.RunID); err != nil {
		return err
	}
	if _, err := river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, job); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// fail marks the run as failed, with what stopped it.
func (s *Store) fail(ctx context.Context, runID uuid.UUID, message string) error {
	_, err := s.pool.Exec(ctx, `UPDATE precheck_runs SET status = 'failed', error = $2, finished_at = now() WHERE id = $1`, runID, message)
	return err
}
