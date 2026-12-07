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
	r, err := rollback.Insert(ctx, tx, clusterID, rollback.StepChecks, undoFixes, false)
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

// AppliedFixes returns the fixes the cluster's checks ran and no rollback has undone, newest first, or
// ErrClusterNotFound.
func (s *Store) AppliedFixes(ctx context.Context, clusterID uuid.UUID) ([]AppliedFix, error) {
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM clusters WHERE id = $1)`, clusterID).Scan(&exists); err != nil {
		return nil, err
	} else if !exists {
		return nil, ErrClusterNotFound
	}
	rows, _ := s.pool.Query(ctx, `SELECT id, coalesce(started_at, created_at), fixes FROM precheck_runs WHERE cluster_id = $1
		ORDER BY created_at DESC, id DESC`, clusterID)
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

// finishRollback marks the rollback done, removing the cluster's checks, or failed with failure, and completes its
// job, in one transaction. A rollback done on the way to deleting the cluster deletes it too, which takes the
// rollback and its log with it.
func (s *Store) finishRollback(ctx context.Context, job *river.Job[RollbackArgs], r rollback.Rollback, failure string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if failure == "" {
		if _, err := tx.Exec(ctx, `DELETE FROM precheck_runs WHERE cluster_id = $1`, r.ClusterID); err != nil {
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
		if _, err := tx.Exec(ctx, `DELETE FROM clusters WHERE id = $1`, r.ClusterID); err != nil {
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

// RollbackWorker works rollbacks of the checks: it undoes the fixes they ran, if asked, then removes the checks.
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
		if failure, err = w.undoFixes(ctx, c, signer, log); err != nil {
			return w.retryOrFail(ctx, job, err)
		}
	} else {
		log(uuid.Nil, LevelInfo, "Keeping the fixes Velrod ran on the nodes, as asked.")
	}
	switch {
	case failure != "":
		log(uuid.Nil, LevelError, failure)
		if r.ThenDelete {
			log(uuid.Nil, LevelInfo, "The cluster stays. Deleting it again carries on from where this stopped.")
		}
	case r.ThenDelete:
		log(uuid.Nil, LevelSuccess, "Finished: the node checks are rolled back too, so Velrod deletes the cluster.")
	default:
		log(uuid.Nil, LevelSuccess, "Finished: the node checks are removed, as if they never ran.")
	}
	if err := w.store.finishRollback(ctx, job, r, failure); err != nil {
		return w.retryOrFail(ctx, job, err)
	}
	slog.Info("rolled checks back", "cluster", c.Name, "rollback", job.Args.RollbackID, "undo fixes", r.UndoFixes, "failed", failure != "")
	if failure == "" && r.ThenDelete {
		slog.Info("deleted cluster", "cluster", c.Name, "rolled back", true)
	}
	return nil
}

// undoFixes undoes the fixes left, newest first, recording each one undone. It returns why the rollback failed, if it
// did, and an error only when it couldn't record how it went.
func (w *RollbackWorker) undoFixes(ctx context.Context, c clusters.Cluster, signer ssh.Signer, log Logger) (string, error) {
	applied, err := w.store.AppliedFixes(ctx, c.ID)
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
