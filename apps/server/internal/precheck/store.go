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

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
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
	// RequestedBy is who asked for it, or no one for a run from before Velrod recorded it
	RequestedBy actor.Actor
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
	// ErrClusterNotFound means the cluster doesn't exist.
	ErrClusterNotFound = scope.ErrClusterNotFound
	// ErrNodeNotFound means the node doesn't exist.
	ErrNodeNotFound = scope.ErrNodeNotFound
	// ErrNotSetUp means the node's cluster isn't set up, so the cluster's own checks cover the node.
	ErrNotSetUp = errors.New("the node's cluster isn't set up")
	// ErrNodeSetUp means the node is part of a setup already, or was in its cluster when Velrod connected it, set up by
	// someone else: the checks would take what's set up for problems.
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

const runColumns = `id, cluster_id, node_id, status, coalesce(error, ''), created_at, started_at, finished_at, fixes, requested_by,
	coalesce(requested_by_name, '')`

func scanRun(row pgx.CollectableRow) (Run, error) {
	var r Run
	var started, finished *time.Time
	err := row.Scan(&r.ID, &r.ClusterID, &r.NodeID, &r.Status, &r.Error, &r.CreatedAt, &started, &finished, &r.Fixes, &r.RequestedBy.ID,
		&r.RequestedBy.Name)
	if started != nil {
		r.StartedAt = *started
	}
	if finished != nil {
		r.FinishedAt = *finished
	}
	return r, err
}

// Start queues a run of the checks on the cluster's nodes. It returns ErrSetUp once the cluster has a setup, or for one
// Velrod connected, ErrClusterNotFound for an unknown cluster, and scope.ErrChecking, ErrSettingUp or ErrRollingBack
// while anything of the cluster's waits or runs.
func (s *Store) Start(ctx context.Context, clusterID uuid.UUID) (Run, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Run{}, err
	}
	// A no-op once committed
	defer func() { _ = tx.Rollback(ctx) }()
	sc, busy, err := scope.LockCluster(ctx, tx, clusterID)
	if err != nil {
		return Run{}, err
	}
	return s.insertRun(ctx, tx, sc, busy, nil)
}

// StartNode queues a run of the checks on one worker added to a cluster that's set up, which joins it on its own. The
// run reads the cluster's other nodes too, changing nothing, to compare the new one with them. Workers of the same
// cluster are checked side by side. It returns ErrNodeNotFound for an unknown node, ErrNotSetUp until the cluster is
// set up, ErrNodeSetUp once the node is part of a setup, and scope.ErrChecking, ErrSettingUp or ErrRollingBack while a
// run of the whole cluster, or of the node, waits or runs.
func (s *Store) StartNode(ctx context.Context, nodeID uuid.UUID) (Run, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Run{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	sc, busy, err := scope.LockNode(ctx, tx, nodeID)
	if err != nil {
		return Run{}, err
	}
	return s.insertRun(ctx, tx, sc, busy, nil)
}

// insertRun adds a run that applies fixes, if any, then checks what sc covers, with the job that works it, and commits
// tx, which holds the cluster with what of sc is busy.
func (s *Store) insertRun(ctx context.Context, tx pgx.Tx, sc scope.Scope, busy scope.Busy, fixes []RunFix) (Run, error) {
	// A setup or rollback stands in the way first, then what's set up, then a check already under way
	for _, err := range busy {
		if err == scope.ErrSettingUp || err == scope.ErrRollingBack {
			return Run{}, err
		}
	}
	// A cluster is checked until it's set up; a node joining it on its own, from then until its own setup. What Velrod
	// connected was set up by someone else, and is never checked
	var connected, setUp, clusterSetUp bool
	if err := tx.QueryRow(ctx, `SELECT `+scope.Connected+`, `+scope.SetUp+`, `+nodes.ClusterSetUp("$1"), sc.Args()...).
		Scan(&connected, &setUp, &clusterSetUp); err != nil {
		return Run{}, err
	}
	switch {
	case connected:
		return Run{}, scope.ErrConnected
	case sc.Node == nil && setUp:
		return Run{}, ErrSetUp
	case sc.Node != nil && setUp:
		return Run{}, ErrNodeSetUp
	case sc.Node != nil && !clusterSetUp:
		return Run{}, ErrNotSetUp
	case slices.Contains(busy, scope.ErrChecking):
		return Run{}, scope.ErrChecking
	}
	if fixes == nil {
		fixes = []RunFix{}
	}
	return s.insertLocked(ctx, tx, sc, fixes)
}

// insertLocked adds the run, with the job that works it, and commits tx, which holds the cluster.
func (s *Store) insertLocked(ctx context.Context, tx pgx.Tx, sc scope.Scope, fixes []RunFix) (Run, error) {
	by := actor.From(ctx)
	// An account removed by now records no ID, and keeps its name
	rows, _ := tx.Query(ctx, `INSERT INTO precheck_runs (cluster_id, node_id, fixes, requested_by, requested_by_name)
		VALUES ($1, $2, $3, (SELECT id FROM users WHERE id = $4), NULLIF($5, '')) RETURNING `+runColumns, sc.Cluster, sc.Node, fixes, by.ID, by.Name)
	run, err := pgx.CollectExactlyOneRow(rows, scanRun)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		switch pgErr.ConstraintName {
		case "precheck_runs_one_active", "precheck_runs_one_active_per_node":
			return Run{}, scope.ErrChecking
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
// was shown. The run must be the latest of its kind: it returns ErrStale once a newer one has checked them,
// ErrRunNotFound for an unknown run, an error wrapping ErrNoFix for a pick that has no fix in it, and what Start or
// StartNode does while anything stands in the way.
func (s *Store) StartFixes(ctx context.Context, runID uuid.UUID, picks []FixPick) (Run, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Run{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// The run checked the whole cluster, or one node, which the new one checks again
	var sc scope.Scope
	err = tx.QueryRow(ctx, `SELECT cluster_id, node_id FROM precheck_runs WHERE id = $1`, runID).Scan(&sc.Cluster, &sc.Node)
	if errors.Is(err, pgx.ErrNoRows) {
		return Run{}, ErrRunNotFound
	}
	if err != nil {
		return Run{}, err
	}
	busy, err := scope.Lock(ctx, tx, sc)
	if err != nil {
		return Run{}, err
	}
	// A check under way may make this run stale; what else stands in the way, insertRun says
	if slices.Contains(busy, scope.ErrChecking) {
		return Run{}, scope.ErrChecking
	}
	var latest bool
	err = tx.QueryRow(ctx, `SELECT $3 = (SELECT id FROM precheck_runs WHERE cluster_id = $1 AND node_id IS NOT DISTINCT FROM $2
		ORDER BY created_at DESC, id DESC LIMIT 1)`, sc.Cluster, sc.Node, runID).Scan(&latest)
	if err != nil {
		return Run{}, err
	}
	if !latest {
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
	return s.insertRun(ctx, tx, sc, busy, fixes)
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
