package setup

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

var (
	// ErrClusterNotFound means the cluster doesn't exist.
	ErrClusterNotFound = errors.New("the cluster doesn't exist")
	// ErrRunning means the cluster already has a setup waiting or in progress.
	ErrRunning = errors.New("the cluster is being set up already")
	// ErrSetUp means a setup of the cluster is done; setting it up again would reset its control plane.
	ErrSetUp = errors.New("the cluster is set up already")
	// ErrChecking means the cluster's nodes are being checked, and setup waits for what the checks find.
	ErrChecking = errors.New("the cluster's nodes are being checked")
	// ErrNotChecked means the nodes haven't all been checked: never, or not since a node was added.
	ErrNotChecked = errors.New("the cluster's nodes haven't all been checked")
	// ErrChecksFailed means the latest check found something that would make setup fail.
	ErrChecksFailed = errors.New("the latest check of the cluster's nodes found problems")
	// ErrNoRun means the cluster hasn't been set up yet.
	ErrNoRun = errors.New("the cluster hasn't been set up yet")
	// ErrRunNotFound means no run has the ID.
	ErrRunNotFound = errors.New("the run doesn't exist")
	// ErrNodeNotFound means the node doesn't exist.
	ErrNodeNotFound = errors.New("the node doesn't exist")
	// ErrClusterNotSetUp means the node's cluster isn't set up, so the cluster's own setup covers the node.
	ErrClusterNotSetUp = errors.New("the node's cluster isn't set up")
	// ErrNodeSetUp means the node is set up already, on its own or with its cluster.
	ErrNodeSetUp = errors.New("the node is set up already")
	// errRunGone means the run was deleted, with its cluster, before the worker got to it
	errRunGone = errors.New("the run no longer exists")
)

const logTable runlog.Table = "setup_logs"

// Store keeps setup runs, their stages and their logs in Postgres.
type Store struct {
	pool *pgxpool.Pool
	jobs *river.Client[pgx.Tx]
}

// NewStore returns a Store backed by pool. Start enqueues runs with jobs, which may be nil for a store that only the
// worker uses.
func NewStore(pool *pgxpool.Pool, jobs *river.Client[pgx.Tx]) *Store {
	return &Store{pool: pool, jobs: jobs}
}

const runColumns = `id, cluster_id, node_id, status, coalesce(error, ''), created_at, started_at, finished_at`

func scanRun(row pgx.CollectableRow) (Run, error) {
	var r Run
	var started, finished *time.Time
	err := row.Scan(&r.ID, &r.ClusterID, &r.NodeID, &r.Status, &r.Error, &r.CreatedAt, &started, &finished)
	r.StartedAt, r.FinishedAt = deref(started), deref(finished)
	return r, err
}

func deref(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

// Start queues a setup of the cluster's nodes; after one that failed, it carries on from where that stopped. Setup
// needs a clean check first: it returns ErrNotChecked unless the
// latest check finished and covered every node, ErrChecksFailed if it found a failure, ErrChecking while one runs,
// ErrRunning while a setup waits or runs, ErrSetUp once one is done, ErrRollingBack while a rollback runs, and
// ErrClusterNotFound for an unknown cluster.
func (s *Store) Start(ctx context.Context, clusterID uuid.UUID) (Run, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Run{}, err
	}
	// A no-op once committed
	defer func() { _ = tx.Rollback(ctx) }()

	// Locks the cluster, as starting a check or a rollback does, so none of them can start together
	if _, err := tx.Exec(ctx, `SELECT 1 FROM clusters WHERE id = $1 FOR UPDATE`, clusterID); err != nil {
		return Run{}, err
	}
	// In a statement of its own, which sees what committed while the lock waited
	var checking, rollingBack, setUp, checked, failed, settingUp bool
	err = tx.QueryRow(ctx, `WITH latest AS (
			SELECT id, status FROM precheck_runs WHERE cluster_id = $1 AND node_id IS NULL ORDER BY created_at DESC, id DESC LIMIT 1
		)
		SELECT
			EXISTS (SELECT 1 FROM precheck_runs WHERE cluster_id = c.id AND status IN ('queued', 'running')),
			EXISTS (SELECT 1 FROM rollbacks WHERE cluster_id = c.id AND status IN ('queued', 'running')),
			EXISTS (SELECT 1 FROM setup_runs WHERE cluster_id = c.id AND node_id IS NULL AND status = 'done'),
			EXISTS (SELECT 1 FROM latest WHERE status = 'done') AND NOT EXISTS (
				SELECT 1 FROM nodes n WHERE n.cluster_id = c.id
					AND NOT EXISTS (SELECT 1 FROM precheck_results r WHERE r.run_id = (SELECT id FROM latest) AND r.node_id = n.id)),
			EXISTS (SELECT 1 FROM precheck_results r WHERE r.run_id = (SELECT id FROM latest) AND r.status = 'failed'),
			EXISTS (SELECT 1 FROM setup_runs WHERE cluster_id = c.id AND status IN ('queued', 'running'))
		FROM clusters c WHERE c.id = $1`, clusterID).Scan(&checking, &rollingBack, &setUp, &checked, &failed, &settingUp)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Run{}, ErrClusterNotFound
	case err != nil:
		return Run{}, err
	case checking:
		return Run{}, ErrChecking
	case rollingBack:
		return Run{}, ErrRollingBack
	case setUp:
		return Run{}, ErrSetUp
	case !checked:
		return Run{}, ErrNotChecked
	case failed:
		return Run{}, ErrChecksFailed
	case settingUp:
		// The index allows one of the cluster's and one per node, so this sees a node's too
		return Run{}, ErrRunning
	}

	// A failed setup is picked up where it stopped, unless a rollback since may have undone some of it
	var previous uuid.UUID
	var resume bool
	err = tx.QueryRow(ctx, `SELECT id, status = 'failed' AND NOT EXISTS (
			SELECT 1 FROM rollbacks b WHERE b.cluster_id = r.cluster_id AND b.node_id IS NULL AND b.step = 'setup' AND b.created_at > r.created_at)
		FROM setup_runs r WHERE cluster_id = $1 AND node_id IS NULL ORDER BY created_at DESC, id DESC LIMIT 1`, clusterID).Scan(&previous, &resume)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Run{}, err
	}

	rows, _ := tx.Query(ctx, `INSERT INTO setup_runs (cluster_id) VALUES ($1) RETURNING `+runColumns, clusterID)
	run, err := pgx.CollectExactlyOneRow(rows, scanRun)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.ConstraintName == "setup_runs_one_active" {
		return Run{}, ErrRunning
	}
	if err != nil {
		return Run{}, err
	}
	if resume {
		if err := takeOver(ctx, tx, previous, run.ID); err != nil {
			return Run{}, err
		}
	}
	// Every node has each of its role's stages, pending unless the failed setup got through them
	if _, err := tx.Exec(ctx, `INSERT INTO setup_stages (run_id, node_id, stage, position)
		SELECT $1, n.id, s.stage, s.position - 1 FROM nodes n,
			unnest(CASE n.role WHEN 'control-plane' THEN $3::text[] ELSE $4::text[] END) WITH ORDINALITY AS s (stage, position)
		WHERE n.cluster_id = $2 ON CONFLICT DO NOTHING`, run.ID, clusterID, stages[nodes.RoleControlPlane], stages[nodes.RoleWorker]); err != nil {
		return Run{}, err
	}
	// In the same transaction, so a run is never left without the job that works it
	if _, err := s.jobs.InsertTx(ctx, tx, Args{RunID: run.ID}, nil); err != nil {
		return Run{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Run{}, err
	}
	return s.withStages(ctx, run)
}

// StartNode queues a setup of one worker added to a cluster that's set up, which joins it on its own: its packages, at
// the Kubernetes release the API server runs, then kubeadm join. After one that failed, it carries on from where that
// stopped. Workers of the same cluster are set up side by side. It needs the node's own latest check to have finished
// with no failures, and no rollback of it since: it returns ErrNotChecked or ErrChecksFailed otherwise. It returns
// ErrNodeNotFound for an unknown node, ErrClusterNotSetUp until the cluster is set up, ErrNodeSetUp for a node set up
// already, and ErrChecking, ErrRunning or ErrRollingBack while the node, or its whole cluster, is being checked, set up
// or rolled back.
func (s *Store) StartNode(ctx context.Context, nodeID uuid.UUID) (Run, error) {
	var clusterID uuid.UUID
	err := s.pool.QueryRow(ctx, `SELECT cluster_id FROM nodes WHERE id = $1`, nodeID).Scan(&clusterID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Run{}, ErrNodeNotFound
	}
	if err != nil {
		return Run{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Run{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Locks the cluster, as every start does, so nothing of the cluster's or the node's can start beside it
	if _, err := tx.Exec(ctx, `SELECT 1 FROM clusters WHERE id = $1 FOR UPDATE`, clusterID); err != nil {
		return Run{}, err
	}
	var exists, clusterSetUp, nodeSetUp, checking, rollingBack, settingUp, checked, failed bool
	err = tx.QueryRow(ctx, `WITH latest AS (
			SELECT id, status, created_at FROM precheck_runs WHERE node_id = $2 ORDER BY created_at DESC, id DESC LIMIT 1
		)
		SELECT EXISTS (SELECT 1 FROM nodes WHERE id = $2 AND cluster_id = c.id), `+nodes.ClusterSetUp("c.id")+`,
			EXISTS (SELECT 1 FROM setup_stages st JOIN setup_runs r ON r.id = st.run_id WHERE st.node_id = $2 AND (r.node_id IS NULL OR r.status = 'done')),
			EXISTS (SELECT 1 FROM precheck_runs WHERE cluster_id = c.id AND (node_id IS NULL OR node_id = $2) AND status IN ('queued', 'running')),
			EXISTS (SELECT 1 FROM rollbacks WHERE cluster_id = c.id AND (node_id IS NULL OR node_id = $2) AND status IN ('queued', 'running')),
			EXISTS (SELECT 1 FROM setup_runs WHERE cluster_id = c.id AND (node_id IS NULL OR node_id = $2) AND status IN ('queued', 'running')),
			EXISTS (SELECT 1 FROM latest WHERE status = 'done'
				AND EXISTS (SELECT 1 FROM precheck_results r WHERE r.run_id = latest.id AND r.node_id = $2)
				AND NOT EXISTS (SELECT 1 FROM rollbacks b WHERE b.node_id = $2 AND b.step = 'checks' AND b.created_at > latest.created_at)),
			EXISTS (SELECT 1 FROM precheck_results r WHERE r.run_id = (SELECT id FROM latest) AND r.status = 'failed')
		FROM clusters c WHERE c.id = $1`, clusterID, nodeID).Scan(&exists, &clusterSetUp, &nodeSetUp, &checking, &rollingBack, &settingUp, &checked, &failed)
	switch {
	case errors.Is(err, pgx.ErrNoRows), err == nil && !exists:
		// Deleted, with its cluster or on its own, while the lock waited
		return Run{}, ErrNodeNotFound
	case err != nil:
		return Run{}, err
	case checking:
		return Run{}, ErrChecking
	case rollingBack:
		return Run{}, ErrRollingBack
	case settingUp:
		return Run{}, ErrRunning
	case !clusterSetUp:
		return Run{}, ErrClusterNotSetUp
	case nodeSetUp:
		return Run{}, ErrNodeSetUp
	case !checked:
		return Run{}, ErrNotChecked
	case failed:
		return Run{}, ErrChecksFailed
	}

	// A failed setup of the node is picked up where it stopped, unless a rollback of it since may have undone some of it
	var previous uuid.UUID
	var resume bool
	err = tx.QueryRow(ctx, `SELECT id, status = 'failed' AND NOT EXISTS (
			SELECT 1 FROM rollbacks b WHERE b.node_id = r.node_id AND b.step = 'setup' AND b.created_at > r.created_at)
		FROM setup_runs r WHERE node_id = $1 ORDER BY created_at DESC, id DESC LIMIT 1`, nodeID).Scan(&previous, &resume)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Run{}, err
	}
	rows, _ := tx.Query(ctx, `INSERT INTO setup_runs (cluster_id, node_id) VALUES ($1, $2) RETURNING `+runColumns, clusterID, nodeID)
	run, err := pgx.CollectExactlyOneRow(rows, scanRun)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		switch pgErr.ConstraintName {
		case "setup_runs_one_active", "setup_runs_one_active_per_node":
			return Run{}, ErrRunning
		case "setup_runs_node_id_fkey":
			return Run{}, ErrNodeNotFound
		}
	}
	if err != nil {
		return Run{}, err
	}
	if resume {
		if err := takeOver(ctx, tx, previous, run.ID); err != nil {
			return Run{}, err
		}
	}
	// A worker's stages, pending unless the failed setup got through them
	if _, err := tx.Exec(ctx, `INSERT INTO setup_stages (run_id, node_id, stage, position)
		SELECT $1, $2, s.stage, s.position - 1 FROM unnest($3::text[]) WITH ORDINALITY AS s (stage, position)
		ON CONFLICT DO NOTHING`, run.ID, nodeID, stages[nodes.RoleWorker]); err != nil {
		return Run{}, err
	}
	if _, err := s.jobs.InsertTx(ctx, tx, Args{RunID: run.ID}, nil); err != nil {
		return Run{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Run{}, err
	}
	return s.withStages(ctx, run)
}

// takeOver moves a failed run's stages and log to run: done stages stay done, and the rest wait, keeping what they changed.
func takeOver(ctx context.Context, tx pgx.Tx, failed, run uuid.UUID) error {
	if _, err := tx.Exec(ctx, `UPDATE setup_stages SET run_id = $2,
			status = CASE WHEN status = 'done' THEN status ELSE 'pending' END,
			error = CASE WHEN status = 'done' THEN error END,
			started_at = CASE WHEN status = 'done' THEN started_at END,
			finished_at = CASE WHEN status = 'done' THEN finished_at END
		WHERE run_id = $1`, failed, run); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE setup_logs SET run_id = $2 WHERE run_id = $1`, failed, run); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM setup_runs WHERE id = $1`, failed); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO setup_logs (run_id, level, message) VALUES ($1, $2, $3)`,
		run, runlog.Info, "Trying again, from where it stopped: the stages that are done stay done, and the rest run again.")
	return err
}

// Latest returns the cluster's most recent setup with its stages, or ErrNoRun.
func (s *Store) Latest(ctx context.Context, clusterID uuid.UUID) (Run, error) {
	rows, _ := s.pool.Query(ctx, `SELECT `+runColumns+` FROM setup_runs WHERE cluster_id = $1 AND node_id IS NULL
		ORDER BY created_at DESC, id DESC LIMIT 1`, clusterID)
	run, err := pgx.CollectExactlyOneRow(rows, scanRun)
	if errors.Is(err, pgx.ErrNoRows) {
		return Run{}, ErrNoRun
	}
	if err != nil {
		return Run{}, err
	}
	return s.withStages(ctx, run)
}

// LatestNode returns the most recent setup of the node's own with its stages, ErrNoRun if there's none, or
// ErrNodeNotFound for an unknown node.
func (s *Store) LatestNode(ctx context.Context, nodeID uuid.UUID) (Run, error) {
	rows, _ := s.pool.Query(ctx, `SELECT `+runColumns+` FROM setup_runs WHERE node_id = $1 ORDER BY created_at DESC, id DESC LIMIT 1`, nodeID)
	run, err := pgx.CollectExactlyOneRow(rows, scanRun)
	if errors.Is(err, pgx.ErrNoRows) {
		var exists bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM nodes WHERE id = $1)`, nodeID).Scan(&exists); err != nil {
			return Run{}, err
		} else if !exists {
			return Run{}, ErrNodeNotFound
		}
		return Run{}, ErrNoRun
	}
	if err != nil {
		return Run{}, err
	}
	return s.withStages(ctx, run)
}

// withStages reads the run's stages, control planes first, as each node goes through them.
func (s *Store) withStages(ctx context.Context, run Run) (Run, error) {
	rows, _ := s.pool.Query(ctx, `SELECT st.node_id, st.stage, st.status, coalesce(st.error, ''), st.started_at, st.finished_at, st.changes
		FROM setup_stages st JOIN nodes n ON n.id = st.node_id
		WHERE st.run_id = $1 ORDER BY n.role = 'worker', n.created_at, n.id, st.position`, run.ID)
	var nodeID uuid.UUID
	var st Stage
	var started, finished *time.Time
	_, err := pgx.ForEachRow(rows, []any{&nodeID, &st.ID, &st.Status, &st.Error, &started, &finished, &st.Changes}, func() error {
		// A stage no longer run, as in a setup from before it was renamed, goes by its ID
		st.Title, st.StartedAt, st.FinishedAt = cmp.Or(stageTitles[st.ID], st.ID), deref(started), deref(finished)
		if len(run.Nodes) == 0 || run.Nodes[len(run.Nodes)-1].NodeID != nodeID {
			run.Nodes = append(run.Nodes, NodeStages{NodeID: nodeID})
		}
		last := &run.Nodes[len(run.Nodes)-1]
		last.Stages = append(last.Stages, st)
		// The next row scans into fresh changes, rather than into the ones this stage keeps
		st = Stage{}
		return nil
	})
	return run, err
}

// Status returns where the run is, or ErrRunNotFound.
func (s *Store) Status(ctx context.Context, runID uuid.UUID) (RunStatus, error) {
	var status RunStatus
	err := s.pool.QueryRow(ctx, `SELECT status FROM setup_runs WHERE id = $1`, runID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrRunNotFound
	}
	return status, err
}

// Logs returns up to limit lines of the run's log, oldest first, starting after the line with ID after.
func (s *Store) Logs(ctx context.Context, runID uuid.UUID, after int64, limit int) ([]runlog.Line, error) {
	return logTable.Read(ctx, s.pool, runID, after, limit)
}

func (s *Store) logger(ctx context.Context, runID uuid.UUID) runlog.Logger {
	return logTable.Writer(ctx, s.pool, runID)
}

// begin marks the run as running and returns its cluster, and its node for a node's own run, or errRunGone.
func (s *Store) begin(ctx context.Context, runID uuid.UUID) (uuid.UUID, *uuid.UUID, error) {
	var clusterID uuid.UUID
	var nodeID *uuid.UUID
	err := s.pool.QueryRow(ctx, `UPDATE setup_runs SET status = 'running', started_at = coalesce(started_at, now())
		WHERE id = $1 RETURNING cluster_id, node_id`, runID).Scan(&clusterID, &nodeID)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, nil, errRunGone
	}
	return clusterID, nodeID, err
}

// remaining returns each node's stages that aren't done, in order: all of them on a first attempt, and on a retry
// the ones left, since a done stage stays done.
func (s *Store) remaining(ctx context.Context, runID uuid.UUID) (map[uuid.UUID][]string, error) {
	rows, _ := s.pool.Query(ctx, `SELECT node_id, stage FROM setup_stages WHERE run_id = $1 AND status <> 'done' ORDER BY position`, runID)
	left := map[uuid.UUID][]string{}
	var nodeID uuid.UUID
	var stage string
	_, err := pgx.ForEachRow(rows, []any{&nodeID, &stage}, func() error {
		left[nodeID] = append(left[nodeID], stage)
		return nil
	})
	return left, err
}

// startStage marks the stage as running on the node, clearing an error from an earlier attempt.
func (s *Store) startStage(ctx context.Context, runID, nodeID uuid.UUID, stage string) error {
	_, err := s.pool.Exec(ctx, `UPDATE setup_stages SET status = 'running', error = NULL, started_at = now(), finished_at = NULL
		WHERE run_id = $1 AND node_id = $2 AND stage = $3`, runID, nodeID, stage)
	return err
}

// finishStage records how the stage ended on the node, adding its changes to any from earlier attempts. The changes
// are kept even when it failed, since they're what undoing it needs.
func (s *Store) finishStage(ctx context.Context, runID, nodeID uuid.UUID, stage string, changes []Change, failure string) error {
	if changes == nil {
		changes = []Change{}
	}
	status, errText := StageDone, (*string)(nil)
	if failure != "" {
		status, errText = StageFailed, &failure
	}
	_, err := s.pool.Exec(ctx, `UPDATE setup_stages SET status = $4, error = $5, finished_at = now(), changes = changes || $6::jsonb
		WHERE run_id = $1 AND node_id = $2 AND stage = $3`, runID, nodeID, stage, status, errText, changes)
	return err
}

// finish marks the run done, or failed with failure, and completes its job, in one transaction.
func (s *Store) finish(ctx context.Context, job *river.Job[Args], failure string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	status, errText := RunDone, (*string)(nil)
	if failure != "" {
		status, errText = RunFailed, &failure
	}
	if _, err := tx.Exec(ctx, `UPDATE setup_runs SET status = $2, error = $3, finished_at = now() WHERE id = $1`, job.Args.RunID, status, errText); err != nil {
		return err
	}
	if _, err := river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, job); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// fail marks the run failed, with what stopped it, and so a stage it left running, which trying again picks up.
func (s *Store) fail(ctx context.Context, runID uuid.UUID, message string) error {
	_, err := s.pool.Exec(ctx, `WITH stages AS (
			UPDATE setup_stages SET status = 'failed', error = $2, finished_at = now() WHERE run_id = $1 AND status = 'running'
		)
		UPDATE setup_runs SET status = 'failed', error = $2, finished_at = now() WHERE id = $1`, runID, message)
	return err
}
