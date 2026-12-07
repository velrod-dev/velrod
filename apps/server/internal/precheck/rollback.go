package precheck

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/rollback"
)

// ErrSetUp means the cluster has a setup, which rests on its checks, so the setup is rolled back before they're rolled back or run again.
var ErrSetUp = errors.New("the cluster has been set up")

// StartRollback queues a rollback of the cluster's checks, which removes them and, with undoFixes, undoes the fixes
// they ran first. It returns ErrNoRun when there's no check to roll back, ErrRunning while one waits or runs, ErrSetUp
// while the cluster has a setup, ErrRollingBack while a rollback waits or runs, and ErrClusterNotFound for an unknown
// cluster.
func (s *Store) StartRollback(ctx context.Context, clusterID uuid.UUID, undoFixes bool) (rollback.Rollback, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return rollback.Rollback{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Locks the cluster, as starting a check, a setup or a rollback does, so none of them can start together
	if _, err := tx.Exec(ctx, `SELECT 1 FROM clusters WHERE id = $1 FOR UPDATE`, clusterID); err != nil {
		return rollback.Rollback{}, err
	}
	// In a statement of its own, which sees what committed while the lock waited
	var checked, checking, setUp bool
	err = tx.QueryRow(ctx, `SELECT
			EXISTS (SELECT 1 FROM precheck_runs WHERE cluster_id = c.id),
			EXISTS (SELECT 1 FROM precheck_runs WHERE cluster_id = c.id AND status IN ('queued', 'running')),
			EXISTS (SELECT 1 FROM setup_runs WHERE cluster_id = c.id)
		FROM clusters c WHERE c.id = $1`, clusterID).Scan(&checked, &checking, &setUp)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return rollback.Rollback{}, ErrClusterNotFound
	case err != nil:
		return rollback.Rollback{}, err
	case checking:
		return rollback.Rollback{}, ErrRunning
	case setUp:
		return rollback.Rollback{}, ErrSetUp
	case !checked:
		return rollback.Rollback{}, ErrNoRun
	}
	r, err := rollback.Insert(ctx, tx, clusterID, nil, rollback.StepChecks, undoFixes, false)
	if errors.Is(err, rollback.ErrActive) {
		return rollback.Rollback{}, ErrRollingBack
	}
	if err != nil {
		return rollback.Rollback{}, err
	}
	if _, err := s.jobs.InsertTx(ctx, tx, RollbackArgs{RollbackID: r.ID}, nil); err != nil {
		return rollback.Rollback{}, err
	}
	return r, tx.Commit(ctx)
}

// StartNodeRollback queues a rollback of a node's own checks, those of a worker joining a cluster that's set up, which
// removes them and, with undoFixes, undoes the fixes they ran first. Other nodes' rollbacks go side by side. It returns
// ErrNodeNotFound for an unknown node, ErrNoRun when the node has no checks of its own, ErrNodeSetUp once it has a
// setup, which rests on them, and ErrRunning, ErrSettingUp or ErrRollingBack while the node, or its whole cluster, is
// being checked, set up or rolled back.
func (s *Store) StartNodeRollback(ctx context.Context, nodeID uuid.UUID, undoFixes bool) (rollback.Rollback, error) {
	var clusterID uuid.UUID
	err := s.pool.QueryRow(ctx, `SELECT cluster_id FROM nodes WHERE id = $1`, nodeID).Scan(&clusterID)
	if errors.Is(err, pgx.ErrNoRows) {
		return rollback.Rollback{}, ErrNodeNotFound
	}
	if err != nil {
		return rollback.Rollback{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return rollback.Rollback{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Locks the cluster, as every start does, so nothing of the cluster's or the node's can start beside it
	if _, err := tx.Exec(ctx, `SELECT 1 FROM clusters WHERE id = $1 FOR UPDATE`, clusterID); err != nil {
		return rollback.Rollback{}, err
	}
	var exists, checked, checking, settingUp, nodeSetUp bool
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM nodes WHERE id = $2 AND cluster_id = c.id),
			EXISTS (SELECT 1 FROM precheck_runs WHERE node_id = $2),
			EXISTS (SELECT 1 FROM precheck_runs WHERE cluster_id = c.id AND (node_id IS NULL OR node_id = $2) AND status IN ('queued', 'running')),
			EXISTS (SELECT 1 FROM setup_runs WHERE cluster_id = c.id AND (node_id IS NULL OR node_id = $2) AND status IN ('queued', 'running')),
			EXISTS (SELECT 1 FROM setup_stages WHERE node_id = $2)
		FROM clusters c WHERE c.id = $1`, clusterID, nodeID).Scan(&exists, &checked, &checking, &settingUp, &nodeSetUp)
	switch {
	case errors.Is(err, pgx.ErrNoRows), err == nil && !exists:
		// Deleted, with its cluster or on its own, while the lock waited
		return rollback.Rollback{}, ErrNodeNotFound
	case err != nil:
		return rollback.Rollback{}, err
	case checking:
		return rollback.Rollback{}, ErrRunning
	case settingUp:
		return rollback.Rollback{}, ErrSettingUp
	case !checked:
		return rollback.Rollback{}, ErrNoRun
	case nodeSetUp:
		return rollback.Rollback{}, ErrNodeSetUp
	}
	r, err := rollback.Insert(ctx, tx, clusterID, &nodeID, rollback.StepChecks, undoFixes, false)
	if errors.Is(err, rollback.ErrActive) {
		return rollback.Rollback{}, ErrRollingBack
	}
	if err != nil {
		return rollback.Rollback{}, err
	}
	if _, err := s.jobs.InsertTx(ctx, tx, RollbackArgs{RollbackID: r.ID}, nil); err != nil {
		return rollback.Rollback{}, err
	}
	return r, tx.Commit(ctx)
}

// AppliedFix is a fix the checks ran on a node, and that no rollback has undone.
type AppliedFix struct {
	RunID  uuid.UUID
	NodeID uuid.UUID
	Check  string
	Title  string
	Fix    Fix
	// RanAt is when its run started
	RanAt time.Time
	// at is its place in its run's fixes
	at int
}

// Undoable reports whether the fix can be undone, and if not, why.
func (a AppliedFix) Undoable() (bool, string) {
	if len(a.Fix.Undo) > 0 {
		return true, ""
	}
	return false, cmp.Or(a.Fix.Irreversible, "It ran before Velrod kept how to undo its fixes.")
}

// AppliedFixes returns the fixes the cluster's checks ran, its nodes' own included, and no rollback has undone, newest
// first, or ErrClusterNotFound.
func (s *Store) AppliedFixes(ctx context.Context, clusterID uuid.UUID) ([]AppliedFix, error) {
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM clusters WHERE id = $1)`, clusterID).Scan(&exists); err != nil {
		return nil, err
	} else if !exists {
		return nil, ErrClusterNotFound
	}
	return s.appliedFixes(ctx, `cluster_id = $1`, clusterID)
}

// AppliedNodeFixes returns the fixes any checks ran on the node, its own or its cluster's, as for a node set up with
// its cluster, and no rollback has undone, newest first, or ErrNodeNotFound.
func (s *Store) AppliedNodeFixes(ctx context.Context, nodeID uuid.UUID) ([]AppliedFix, error) {
	var clusterID uuid.UUID
	err := s.pool.QueryRow(ctx, `SELECT cluster_id FROM nodes WHERE id = $1`, nodeID).Scan(&clusterID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNodeNotFound
	}
	if err != nil {
		return nil, err
	}
	all, err := s.appliedFixes(ctx, `cluster_id = $1`, clusterID)
	return slices.DeleteFunc(all, func(a AppliedFix) bool { return a.NodeID != nodeID }), err
}

func (s *Store) appliedFixes(ctx context.Context, where string, id uuid.UUID) ([]AppliedFix, error) {
	rows, _ := s.pool.Query(ctx, `SELECT id, coalesce(started_at, created_at), fixes FROM precheck_runs WHERE `+where+`
		ORDER BY created_at DESC, id DESC`, id)
	var applied []AppliedFix
	var runID uuid.UUID
	var ranAt time.Time
	var fixes []RunFix
	_, err := pgx.ForEachRow(rows, []any{&runID, &ranAt, &fixes}, func() error {
		// The last to run first, as undoing goes
		for i, f := range slices.Backward(fixes) {
			if f.Ran && !f.Undone {
				applied = append(applied, AppliedFix{RunID: runID, NodeID: f.NodeID, Check: f.Check, Title: f.Title, Fix: f.Fix, RanAt: ranAt, at: i})
			}
		}
		fixes = nil
		return nil
	})
	return applied, err
}

// markUndone records that a rollback undid the fix.
func (s *Store) markUndone(ctx context.Context, a AppliedFix) error {
	_, err := s.pool.Exec(ctx, `UPDATE precheck_runs SET fixes = jsonb_set(fixes, ARRAY[$2, 'undone'], 'true') WHERE id = $1`,
		a.RunID, strconv.Itoa(a.at))
	return err
}

// finishRollback marks the rollback done, removing the checks it rolled back, the cluster's or the node's own, or
// failed with failure, and completes its job, in one transaction. A rollback done on the way to deleting the cluster,
// or removing the node, deletes it too, which takes the rollback and its log with it.
func (s *Store) finishRollback(ctx context.Context, job *river.Job[RollbackArgs], r rollback.Rollback, failure string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if failure == "" {
		del, id := `DELETE FROM precheck_runs WHERE cluster_id = $1`, r.ClusterID
		if r.NodeID != nil {
			del, id = `DELETE FROM precheck_runs WHERE node_id = $1`, *r.NodeID
		}
		if _, err := tx.Exec(ctx, del, id); err != nil {
			return err
		}
	}
	if err := rollback.Finish(ctx, tx, job.Args.RollbackID, failure); err != nil {
		return err
	}
	if _, err := river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, job); err != nil {
		return err
	}
	if failure == "" && r.ThenDelete {
		del, id := `DELETE FROM clusters WHERE id = $1`, r.ClusterID
		if r.NodeID != nil {
			del, id = `DELETE FROM nodes WHERE id = $1`, *r.NodeID
		}
		if _, err := tx.Exec(ctx, del, id); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// RollbackArgs is the job that works one rollback of the checks.
type RollbackArgs struct {
	RollbackID uuid.UUID `json:"rollbackId"`
}

func (RollbackArgs) Kind() string { return "checks-rollback" }

// InsertOpts gives a rollback two more tries after a database error. A retry undoes only the fixes left.
func (RollbackArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 3} }

// RollbackWorker works rollbacks of the checks, a cluster's or a node's own: it undoes the fixes they ran, if asked,
// then removes the checks.
type RollbackWorker struct {
	river.WorkerDefaults[RollbackArgs]
	store    *Store
	clusters ClusterGetter
	keys     SignerSource
	// undo is UndoFixes, unless a test replaces it
	undo func(ctx context.Context, signer ssh.Signer, c clusters.Cluster, known map[uuid.UUID]ssh.PublicKey, undo []RunFix, log Logger) Applied
}

// NewRollbackWorker returns a RollbackWorker that records rollbacks with store.
func NewRollbackWorker(store *Store, clusters ClusterGetter, keys SignerSource) *RollbackWorker {
	return &RollbackWorker{store: store, clusters: clusters, keys: keys, undo: UndoFixes}
}

// Timeout leaves a minute beyond the time undoing a node's fixes may take, restart included.
func (w *RollbackWorker) Timeout(*river.Job[RollbackArgs]) time.Duration {
	return fixTimeout + time.Minute
}

// Work undoes the fixes left to undo, if the rollback asks, and removes the checks once they're all undone. A bug in it fails the run as an error would, rather than leave it unfinished.
func (w *RollbackWorker) Work(ctx context.Context, job *river.Job[RollbackArgs]) (err error) {
	var bug error
	defer func() {
		if bug != nil {
			err = w.retryOrFail(ctx, job, bug)
		}
	}()
	defer jobs.Recover(&bug)
	return w.work(ctx, job)
}

func (w *RollbackWorker) work(ctx context.Context, job *river.Job[RollbackArgs]) error {
	r, err := rollback.Begin(ctx, w.store.pool, job.Args.RollbackID)
	if errors.Is(err, rollback.ErrGone) {
		return nil
	}
	if err != nil {
		return w.retryOrFail(ctx, job, err)
	}
	c, err := w.clusters.Get(ctx, r.ClusterID)
	if errors.Is(err, clusters.ErrNotFound) {
		return nil
	}
	if err != nil {
		return w.retryOrFail(ctx, job, err)
	}
	// What the rollback covers, as its log names it
	whose, removed := "the nodes", "the node checks are"
	if r.NodeID != nil {
		i := slices.IndexFunc(c.Nodes, func(n nodes.Node) bool { return n.ID == *r.NodeID })
		if i == -1 {
			// Deleted since it began, which takes the rollback with it
			return nil
		}
		whose, removed = c.Nodes[i].Name, c.Nodes[i].Name+"'s checks are"
	}
	log := Logger(rollback.LogTable.Writer(ctx, w.store.pool, job.Args.RollbackID))
	if job.Attempt > 1 {
		log(uuid.Nil, LevelInfo, fmt.Sprintf("Trying again, from where it stopped: attempt %d of %d.", job.Attempt, job.MaxAttempts))
	}

	failure := ""
	if r.UndoFixes {
		signer, err := w.keys.Signer(ctx)
		if err != nil {
			message := fmt.Sprintf("Velrod couldn't read its SSH key: %v.", err)
			log(uuid.Nil, LevelError, message)
			return w.giveUp(ctx, job, message)
		}
		if failure, err = w.undoFixes(ctx, c, r.NodeID, signer, log); err != nil {
			return w.retryOrFail(ctx, job, err)
		}
	} else {
		log(uuid.Nil, LevelInfo, fmt.Sprintf("Keeping the fixes Velrod ran on %s, as asked.", whose))
	}
	switch {
	case failure != "" && r.ThenDelete && r.NodeID != nil:
		log(uuid.Nil, LevelError, failure)
		log(uuid.Nil, LevelInfo, fmt.Sprintf("%s stays. Removing it again carries on from where this stopped.", whose))
	case failure != "":
		log(uuid.Nil, LevelError, failure)
		if r.ThenDelete {
			log(uuid.Nil, LevelInfo, "The cluster stays. Deleting it again carries on from where this stopped.")
		}
	case r.ThenDelete && r.NodeID != nil:
		log(uuid.Nil, LevelSuccess, fmt.Sprintf("Finished: %s's checks are rolled back too, so Velrod removes it from %s.", whose, c.Name))
	case r.ThenDelete:
		log(uuid.Nil, LevelSuccess, "Finished: the node checks are rolled back too, so Velrod deletes the cluster.")
	default:
		log(uuid.Nil, LevelSuccess, fmt.Sprintf("Finished: %s removed, as if they never ran.", removed))
	}
	if err := w.store.finishRollback(ctx, job, r, failure); err != nil {
		return w.retryOrFail(ctx, job, err)
	}
	slog.Info("rolled checks back", "cluster", c.Name, "of", whose, "rollback", job.Args.RollbackID, "undo fixes", r.UndoFixes, "failed", failure != "")
	if failure == "" && r.ThenDelete {
		slog.Info("deleted cluster", "cluster", c.Name, "rolled back", true)
	}
	return nil
}

// undoFixes undoes the fixes left, the cluster's or, with nodeID, the node's own, newest first, recording each one
// undone. It returns why the rollback failed, if it did, and an error only when it couldn't record how it went.
func (w *RollbackWorker) undoFixes(ctx context.Context, c clusters.Cluster, nodeID *uuid.UUID, signer ssh.Signer, log Logger) (string, error) {
	var applied []AppliedFix
	var err error
	if nodeID != nil {
		applied, err = w.store.AppliedNodeFixes(ctx, *nodeID)
	} else {
		applied, err = w.store.AppliedFixes(ctx, c.ID)
	}
	if err != nil {
		return "", err
	}
	var undo []RunFix
	var from []AppliedFix
	for _, a := range applied {
		if ok, why := a.Undoable(); !ok {
			log(a.NodeID, LevelWarning, fmt.Sprintf("Keeping the fix for %s, which can't be undone: %s", a.Title, why))
			continue
		}
		undo = append(undo, RunFix{NodeID: a.NodeID, Check: a.Check, Title: a.Title, Fix: Fix{Commands: a.Fix.Undo, Restart: a.Fix.UndoRestart}})
		from = append(from, a)
	}
	if len(undo) == 0 {
		log(uuid.Nil, LevelInfo, "There are no fixes to undo.")
		return "", nil
	}
	known, err := nodes.HostKeys(ctx, w.store.pool, c.ID)
	if err != nil {
		return "", err
	}
	log(uuid.Nil, LevelInfo, fmt.Sprintf("Undoing %s, newest first.", plural(len(undo), "fix", "fixes")))
	result := w.undo(ctx, signer, c, known, undo, log)

	// Even when the worker is stopping: a host key put back that isn't recorded would lock Velrod out of its node
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	for id, key := range result.Renewed {
		if err := nodes.ReplaceHostKey(record, w.store.pool, id, key); err != nil {
			return "", fmt.Errorf("record node %s's host key: %w", id, err)
		}
	}
	for _, i := range result.Done {
		if err := w.store.markUndone(record, from[i]); err != nil {
			return "", fmt.Errorf("record an undone fix: %w", err)
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var failed []string
	for _, n := range c.Nodes {
		for i, fix := range undo {
			if fix.NodeID == n.ID && !slices.Contains(result.Done, i) {
				failed = append(failed, n.Name)
				break
			}
		}
	}
	if len(failed) > 0 {
		return fmt.Sprintf("Rollback failed on %s.", joinAnd(failed)), nil
	}
	return "", nil
}

func (w *RollbackWorker) retryOrFail(ctx context.Context, job *river.Job[RollbackArgs], err error) error {
	if stopped := jobs.Interrupted(ctx, err); stopped != nil {
		return stopped
	}
	if job.Attempt < job.MaxAttempts {
		return err
	}
	// Even once the job's time is up, or the rollback would stay running for good
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	message := fmt.Sprintf("Velrod couldn't finish the rollback: %v.", err)
	rollback.LogTable.Writer(ctx, w.store.pool, job.Args.RollbackID)(uuid.Nil, LevelError, message)
	return w.giveUp(ctx, job, message)
}

func (w *RollbackWorker) giveUp(ctx context.Context, job *river.Job[RollbackArgs], message string) error {
	if err := rollback.Fail(ctx, w.store.pool, job.Args.RollbackID, message); err != nil {
		return err
	}
	return river.JobCancel(errors.New(message))
}
