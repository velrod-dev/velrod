package precheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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

// RunStatus is where a run of the checks is.
type RunStatus string

const (
	RunQueued  RunStatus = "queued"
	RunRunning RunStatus = "running"
	RunDone    RunStatus = "done"
	// RunFailed means the run couldn't check the nodes at all, as when Velrod's SSH key can't be read
	RunFailed RunStatus = "failed"
)

// Run is one pass of the checks over a cluster's nodes, or over one node joining it once it's set up.
type Run struct {
	ID        uuid.UUID
	ClusterID uuid.UUID
	// NodeID is the node a run checks on its own, as it joins a cluster that's set up; nil for the whole cluster
	NodeID *uuid.UUID
	Status RunStatus
	// Error says why a failed run couldn't check the nodes
	Error string
	// StartedAt and FinishedAt are zero until the run gets that far
	CreatedAt, StartedAt, FinishedAt time.Time
	// Nodes holds each node's results once the run is done, control planes first
	Nodes []NodeResults
	// Fixes are what the run applies before it checks, in the order it applies them; none for a plain check
	Fixes []RunFix
}

// RunFix is a fix a run applies: the result it's for, on which node, and what it runs.
type RunFix struct {
	NodeID uuid.UUID `json:"nodeId"`
	Check  string    `json:"check"`
	Title  string    `json:"title"`
	Fix    Fix       `json:"fix"`
	// Ran is whether its commands ran, in whole or in part, and Undone whether a rollback has undone it since
	Ran    bool `json:"ran,omitempty"`
	Undone bool `json:"undone,omitempty"`
}

// FixPick picks a fix to apply, by the node and check of the result it's for.
type FixPick struct {
	NodeID uuid.UUID
	Check  string
}

// NodeResults are the results of one node, in the order the checks ran.
type NodeResults struct {
	NodeID  uuid.UUID
	Results []Result
}

var (
	// ErrRunning means the cluster already has a run waiting or in progress.
	ErrRunning = errors.New("the cluster's nodes are being checked already")
	// ErrSettingUp means the cluster is being set up, and checking or fixing its nodes now would get in the way.
	ErrSettingUp = errors.New("the cluster is being set up")
	// ErrRollingBack means the cluster is being rolled back, which checking or fixing its nodes would get in the way of.
	ErrRollingBack = errors.New("the cluster is being rolled back")
	// ErrClusterNotFound means the cluster doesn't exist.
	ErrClusterNotFound = errors.New("the cluster doesn't exist")
	// ErrNodeNotFound means the node doesn't exist.
	ErrNodeNotFound = errors.New("the node doesn't exist")
	// ErrNotSetUp means the node's cluster isn't set up, so the cluster's own checks cover the node.
	ErrNotSetUp = errors.New("the node's cluster isn't set up")
	// ErrNodeSetUp means the node is part of a setup already, whose changes the checks would take for problems.
	ErrNodeSetUp = errors.New("the node is set up")
	// ErrNoRun means the cluster's nodes haven't been checked yet.
	ErrNoRun = errors.New("the cluster's nodes haven't been checked yet")
	// ErrRunNotFound means no run has the ID.
	ErrRunNotFound = errors.New("the run doesn't exist")
	// ErrStale means the cluster was checked again after the run, so its fixes may not be what the nodes need now.
	ErrStale = errors.New("the cluster's nodes were checked again since")
	// ErrNoFix means a picked result doesn't exist in the run, or has no fix.
	ErrNoFix = errors.New("no such fix")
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

const runColumns = `id, cluster_id, node_id, status, coalesce(error, ''), created_at, started_at, finished_at, fixes`

func scanRun(row pgx.CollectableRow) (Run, error) {
	var r Run
	var started, finished *time.Time
	err := row.Scan(&r.ID, &r.ClusterID, &r.NodeID, &r.Status, &r.Error, &r.CreatedAt, &started, &finished, &r.Fixes)
	if started != nil {
		r.StartedAt = *started
	}
	if finished != nil {
		r.FinishedAt = *finished
	}
	return r, err
}

// Start queues a run of the checks on the cluster's nodes. It returns ErrRunning if one is
// waiting or in progress already, ErrSettingUp, ErrRollingBack or ErrSetUp while a setup or rollback runs or a setup
// stands, and ErrClusterNotFound for an unknown cluster.
func (s *Store) Start(ctx context.Context, clusterID uuid.UUID) (Run, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Run{}, err
	}
	// A no-op once committed
	defer func() { _ = tx.Rollback(ctx) }()

	return s.insertRun(ctx, tx, clusterID, nil, nil)
}

// StartNode queues a run of the checks on one worker added to a cluster that's set up, which joins it on its own. The
// run reads the cluster's other nodes too, changing nothing, to compare the new one with them. Workers of the same
// cluster are checked side by side. It returns ErrNodeNotFound for an unknown node, ErrNotSetUp until the cluster is
// set up, ErrNodeSetUp once the node is part of a setup, and ErrRunning, ErrSettingUp or ErrRollingBack while a run
// of the whole cluster, or of the node, waits or runs.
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
	return s.insertRun(ctx, tx, clusterID, &nodeID, nil)
}

// insertRun adds a run that applies fixes, if any, then checks the cluster, or the node given, with the job that works
// it, and commits tx.
func (s *Store) insertRun(ctx context.Context, tx pgx.Tx, clusterID uuid.UUID, nodeID *uuid.UUID, fixes []RunFix) (Run, error) {
	if fixes == nil {
		fixes = []RunFix{}
	}
	// Locks the cluster, as starting a setup or its rollback does, so a check can't start beside either
	if _, err := tx.Exec(ctx, `SELECT 1 FROM clusters WHERE id = $1 FOR UPDATE`, clusterID); err != nil {
		return Run{}, err
	}
	if nodeID != nil {
		if err := nodeCanBeChecked(ctx, tx, clusterID, *nodeID); err != nil {
			return Run{}, err
		}
		return s.insertLocked(ctx, tx, clusterID, nodeID, fixes)
	}
	// In a statement of its own, which sees what committed while the lock waited
	var settingUp, rollingBack, setUp, checking bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM setup_runs WHERE cluster_id = c.id AND status IN ('queued', 'running')),
			EXISTS (SELECT 1 FROM rollbacks WHERE cluster_id = c.id AND status IN ('queued', 'running')),
			EXISTS (SELECT 1 FROM setup_runs WHERE cluster_id = c.id),
			EXISTS (SELECT 1 FROM precheck_runs WHERE cluster_id = c.id AND status IN ('queued', 'running'))
		FROM clusters c WHERE c.id = $1`, clusterID).Scan(&settingUp, &rollingBack, &setUp, &checking)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Run{}, ErrClusterNotFound
	case err != nil:
		return Run{}, err
	case settingUp:
		return Run{}, ErrSettingUp
	case rollingBack:
		return Run{}, ErrRollingBack
	case setUp:
		return Run{}, ErrSetUp
	case checking:
		// The index allows one of the cluster's and one per node, so this sees a node's too
		return Run{}, ErrRunning
	}
	return s.insertLocked(ctx, tx, clusterID, nil, fixes)
}

// nodeCanBeChecked returns why the node can't be checked on its own now, if it can't, in tx, which holds its cluster.
// Runs of the whole cluster and of the node itself stand in the way; other nodes', which go side by side, don't.
func nodeCanBeChecked(ctx context.Context, tx pgx.Tx, clusterID, nodeID uuid.UUID) error {
	var exists, setUp, nodeSetUp, rollingBack, settingUp, checking bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM nodes WHERE id = $2 AND cluster_id = c.id), `+nodes.ClusterSetUp("c.id")+`,
			EXISTS (SELECT 1 FROM setup_stages WHERE node_id = $2),
			EXISTS (SELECT 1 FROM rollbacks WHERE cluster_id = c.id AND (node_id IS NULL OR node_id = $2) AND status IN ('queued', 'running')),
			EXISTS (SELECT 1 FROM setup_runs WHERE cluster_id = c.id AND (node_id IS NULL OR node_id = $2) AND status IN ('queued', 'running')),
			EXISTS (SELECT 1 FROM precheck_runs WHERE cluster_id = c.id AND (node_id IS NULL OR node_id = $2) AND status IN ('queued', 'running'))
		FROM clusters c WHERE c.id = $1`, clusterID, nodeID).Scan(&exists, &setUp, &nodeSetUp, &rollingBack, &settingUp, &checking)
	switch {
	case errors.Is(err, pgx.ErrNoRows), err == nil && !exists:
		// Deleted, with its cluster or on its own, while the lock waited
		return ErrNodeNotFound
	case err != nil:
		return err
	case rollingBack:
		return ErrRollingBack
	case settingUp:
		return ErrSettingUp
	case nodeSetUp:
		return ErrNodeSetUp
	case !setUp:
		return ErrNotSetUp
	case checking:
		return ErrRunning
	}
	return nil
}

// insertLocked adds the run, with the job that works it, and commits tx, which holds the cluster.
func (s *Store) insertLocked(ctx context.Context, tx pgx.Tx, clusterID uuid.UUID, nodeID *uuid.UUID, fixes []RunFix) (Run, error) {
	rows, _ := tx.Query(ctx, `INSERT INTO precheck_runs (cluster_id, node_id, fixes) VALUES ($1, $2, $3) RETURNING `+runColumns,
		clusterID, nodeID, fixes)
	run, err := pgx.CollectExactlyOneRow(rows, scanRun)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		switch pgErr.ConstraintName {
		case "precheck_runs_one_active", "precheck_runs_one_active_per_node":
			return Run{}, ErrRunning
		case "precheck_runs_cluster_id_fkey":
			return Run{}, ErrClusterNotFound
		case "precheck_runs_node_id_fkey":
			return Run{}, ErrNodeNotFound
		}
	}
	if err != nil {
		return Run{}, err
	}
	// In the same transaction, so a run is never left without the job that works it
	if _, err := s.jobs.InsertTx(ctx, tx, Args{RunID: run.ID, Fixing: len(fixes) > 0}, nil); err != nil {
		return Run{}, err
	}
	return run, tx.Commit(ctx)
}

// StartFixes queues a run that applies the picked fixes from the run with runID, then checks again what that run
// checked: the cluster, or the one node joining it. The fixes are copied from that run's results, so what runs is what
// was shown. The run must be the latest of its kind: it returns ErrRunning while another of the same cluster or node is
// waiting or in progress, ErrStale once a newer one has checked them, ErrRunNotFound for an unknown run, an error
// wrapping ErrNoFix for a pick that has no fix in it, and what Start or StartNode does while a setup or rollback stands
// in the way.
func (s *Store) StartFixes(ctx context.Context, runID uuid.UUID, picks []FixPick) (Run, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Run{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// A run of the whole cluster is held up by any other, and one of a node by the cluster's or the node's own
	var clusterID uuid.UUID
	var nodeID *uuid.UUID
	var latest, active bool
	err = tx.QueryRow(ctx, `SELECT r.cluster_id, r.node_id,
			r.id = (SELECT id FROM precheck_runs WHERE cluster_id = r.cluster_id AND node_id IS NOT DISTINCT FROM r.node_id
				ORDER BY created_at DESC, id DESC LIMIT 1),
			EXISTS (SELECT 1 FROM precheck_runs a WHERE a.cluster_id = r.cluster_id AND a.status IN ('queued', 'running')
				AND (r.node_id IS NULL OR a.node_id IS NULL OR a.node_id = r.node_id))
		FROM precheck_runs r WHERE r.id = $1`, runID).Scan(&clusterID, &nodeID, &latest, &active)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Run{}, ErrRunNotFound
	case err != nil:
		return Run{}, err
	case active:
		return Run{}, ErrRunning
	case !latest:
		return Run{}, ErrStale
	}

	// In the order the run reported them, control planes first, so that's the order they're applied in
	rows, _ := tx.Query(ctx, `SELECT r.node_id, r.check_id, r.title, r.fix
		FROM precheck_results r JOIN nodes n ON n.id = r.node_id
		WHERE r.run_id = $1 AND r.fix IS NOT NULL ORDER BY n.role = 'worker', n.created_at, n.id, r.position`, runID)
	available, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (RunFix, error) {
		var f RunFix
		err := row.Scan(&f.NodeID, &f.Check, &f.Title, &f.Fix)
		return f, err
	})
	if err != nil {
		return Run{}, err
	}
	wanted := make(map[FixPick]bool, len(picks))
	for _, p := range picks {
		if !slices.ContainsFunc(available, func(f RunFix) bool { return f.NodeID == p.NodeID && f.Check == p.Check }) {
			return Run{}, fmt.Errorf("%w: the %s check on node %s", ErrNoFix, p.Check, p.NodeID)
		}
		wanted[p] = true
	}
	var fixes []RunFix
	for _, f := range available {
		if wanted[FixPick{f.NodeID, f.Check}] {
			fixes = append(fixes, f)
		}
	}
	if len(fixes) == 0 {
		return Run{}, fmt.Errorf("%w: none was picked", ErrNoFix)
	}
	return s.insertRun(ctx, tx, clusterID, nodeID, fixes)
}

// Latest returns the most recent run of the whole cluster with its results, or ErrNoRun.
func (s *Store) Latest(ctx context.Context, clusterID uuid.UUID) (Run, error) {
	return s.latest(ctx, `cluster_id = $1 AND node_id IS NULL`, clusterID)
}

// LatestNode returns the most recent run of the node's own checks with its results, ErrNoRun if there's none, or
// ErrNodeNotFound for an unknown node.
func (s *Store) LatestNode(ctx context.Context, nodeID uuid.UUID) (Run, error) {
	run, err := s.latest(ctx, `node_id = $1`, nodeID)
	if errors.Is(err, ErrNoRun) {
		var exists bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM nodes WHERE id = $1)`, nodeID).Scan(&exists); err != nil {
			return Run{}, err
		} else if !exists {
			return Run{}, ErrNodeNotFound
		}
	}
	return run, err
}

// latest returns the newest run that matches where, given id as $1, with its results, or ErrNoRun.
func (s *Store) latest(ctx context.Context, where string, id uuid.UUID) (Run, error) {
	rows, _ := s.pool.Query(ctx, `SELECT `+runColumns+` FROM precheck_runs WHERE `+where+`
		ORDER BY created_at DESC, id DESC LIMIT 1`, id)
	run, err := pgx.CollectExactlyOneRow(rows, scanRun)
	if errors.Is(err, pgx.ErrNoRows) {
		return Run{}, ErrNoRun
	}
	if err != nil {
		return Run{}, err
	}

	rows, _ = s.pool.Query(ctx, `SELECT r.node_id, r.check_id, r.title, r.status, r.message, r.fix
		FROM precheck_results r JOIN nodes n ON n.id = r.node_id
		WHERE r.run_id = $1 ORDER BY n.role = 'worker', n.created_at, n.id, r.position`, run.ID)
	var nodeID uuid.UUID
	var r Result
	_, err = pgx.ForEachRow(rows, []any{&nodeID, &r.Check, &r.Title, &r.Status, &r.Message, &r.Fix}, func() error {
		if len(run.Nodes) == 0 || run.Nodes[len(run.Nodes)-1].NodeID != nodeID {
			run.Nodes = append(run.Nodes, NodeResults{NodeID: nodeID})
		}
		last := &run.Nodes[len(run.Nodes)-1]
		last.Results = append(last.Results, r)
		// The next row scans into a fresh fix, rather than into the one this result keeps
		r = Result{}
		return nil
	})
	return run, err
}

// Status returns where the run is, or ErrRunNotFound.
func (s *Store) Status(ctx context.Context, runID uuid.UUID) (RunStatus, error) {
	var status RunStatus
	err := s.pool.QueryRow(ctx, `SELECT status FROM precheck_runs WHERE id = $1`, runID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrRunNotFound
	}
	return status, err
}

// LogLine is one line of a run's log.
type LogLine = runlog.Line

// Logs returns up to limit lines of the run's log, oldest first, starting after the line with ID after.
func (s *Store) Logs(ctx context.Context, runID uuid.UUID, after int64, limit int) ([]LogLine, error) {
	return logTable.Read(ctx, s.pool, runID, after, limit)
}

const logTable runlog.Table = "precheck_logs"

// logger returns a Logger that appends to the run's log.
func (s *Store) logger(ctx context.Context, runID uuid.UUID) Logger {
	return logTable.Writer(ctx, s.pool, runID)
}

// begin marks the run as running and returns its cluster, the node it checks on its own if any, and the fixes it
// applies, or errRunGone.
func (s *Store) begin(ctx context.Context, runID uuid.UUID) (uuid.UUID, *uuid.UUID, []RunFix, error) {
	var clusterID uuid.UUID
	var nodeID *uuid.UUID
	var fixes []RunFix
	err := s.pool.QueryRow(ctx, `UPDATE precheck_runs SET status = 'running', started_at = coalesce(started_at, now())
		WHERE id = $1 RETURNING cluster_id, node_id, fixes`, runID).Scan(&clusterID, &nodeID, &fixes)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, nil, nil, errRunGone
	}
	return clusterID, nodeID, fixes, err
}

// recordFixes records the run's fixes as they are now: which ran, and which a rollback has undone.
func (s *Store) recordFixes(ctx context.Context, runID uuid.UUID, fixes []RunFix) error {
	_, err := s.pool.Exec(ctx, `UPDATE precheck_runs SET fixes = $2 WHERE id = $1`, runID, fixes)
	return err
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
	var fixes []*string
	for _, report := range reports {
		for i, r := range report.Results {
			nodeIDs = append(nodeIDs, report.NodeID)
			positions = append(positions, int32(i))
			checkIDs, titles = append(checkIDs, r.Check), append(titles, r.Title)
			statuses, messages = append(statuses, string(r.Status)), append(messages, r.Message)
			var fix *string
			if r.Fix != nil {
				b, err := json.Marshal(r.Fix)
				if err != nil {
					return err
				}
				fix = new(string(b))
			}
			fixes = append(fixes, fix)
		}
		if report.HostKey != nil {
			if err := nodes.RecordHostKey(ctx, tx, report.NodeID, report.HostKey); err != nil {
				return err
			}
		}
	}
	// Joined with nodes, so a node deleted during the run is left out instead of failing the insert
	if _, err := tx.Exec(ctx, `INSERT INTO precheck_results (run_id, node_id, position, check_id, title, status, message, fix)
		SELECT $1, r.node_id, r.position, r.check_id, r.title, r.status, r.message, r.fix::jsonb
		FROM unnest($2::uuid[], $3::int[], $4::text[], $5::text[], $6::text[], $7::text[], $8::text[])
			AS r (node_id, position, check_id, title, status, message, fix)
		JOIN nodes n ON n.id = r.node_id`,
		job.Args.RunID, nodeIDs, positions, checkIDs, titles, statuses, messages, fixes); err != nil {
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
