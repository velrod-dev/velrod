package setup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

var (
	// ErrRollingBack means the cluster's setup is being rolled back.
	ErrRollingBack = errors.New("the cluster's setup is being rolled back")
	// ErrNoRollback means the cluster's setup was never rolled back.
	ErrNoRollback = errors.New("the cluster's setup hasn't been rolled back")
)

const rollbackLogTable runlog.Table = "rollback_logs"

// Rollback undoes every change setup made on a cluster's nodes, newest first, then removes the setups, as if they
// never ran.
type Rollback struct {
	ID        uuid.UUID
	ClusterID uuid.UUID
	Status    RunStatus
	// Error says why a failed rollback failed
	Error string
	// StartedAt and FinishedAt are zero until the rollback gets that far
	CreatedAt, StartedAt, FinishedAt time.Time
}

const rollbackColumns = `id, cluster_id, status, coalesce(error, ''), created_at, started_at, finished_at`

func scanRollback(row pgx.CollectableRow) (Rollback, error) {
	var r Rollback
	var started, finished *time.Time
	err := row.Scan(&r.ID, &r.ClusterID, &r.Status, &r.Error, &r.CreatedAt, &started, &finished)
	r.StartedAt, r.FinishedAt = deref(started), deref(finished)
	return r, err
}

// StartRollback queues a rollback of the cluster's setup. It returns ErrNoRun when there's no setup to roll back,
// ErrRunning while a setup waits or runs, ErrChecking while a check does, ErrRollingBack while a rollback does, and
// ErrClusterNotFound for an unknown cluster.
func (s *Store) StartRollback(ctx context.Context, clusterID uuid.UUID) (Rollback, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Rollback{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Locks the cluster, as starting a check or a setup does, so none of them can start together
	var setUp, settingUp, checking bool
	err = tx.QueryRow(ctx, `SELECT
			EXISTS (SELECT 1 FROM setup_runs WHERE cluster_id = c.id),
			EXISTS (SELECT 1 FROM setup_runs WHERE cluster_id = c.id AND status IN ('queued', 'running')),
			EXISTS (SELECT 1 FROM precheck_runs WHERE cluster_id = c.id AND status IN ('queued', 'running'))
		FROM clusters c WHERE c.id = $1 FOR UPDATE OF c`, clusterID).Scan(&setUp, &settingUp, &checking)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Rollback{}, ErrClusterNotFound
	case err != nil:
		return Rollback{}, err
	case settingUp:
		return Rollback{}, ErrRunning
	case checking:
		return Rollback{}, ErrChecking
	case !setUp:
		return Rollback{}, ErrNoRun
	}
	rows, _ := tx.Query(ctx, `INSERT INTO rollbacks (cluster_id, step) VALUES ($1, 'setup') RETURNING `+rollbackColumns, clusterID)
	rollback, err := pgx.CollectExactlyOneRow(rows, scanRollback)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.ConstraintName == "rollbacks_one_active" {
		return Rollback{}, ErrRollingBack
	}
	if err != nil {
		return Rollback{}, err
	}
	if _, err := s.jobs.InsertTx(ctx, tx, RollbackArgs{RollbackID: rollback.ID}, nil); err != nil {
		return Rollback{}, err
	}
	return rollback, tx.Commit(ctx)
}

// LatestRollback returns the cluster's most recent rollback, or ErrNoRollback.
func (s *Store) LatestRollback(ctx context.Context, clusterID uuid.UUID) (Rollback, error) {
	rows, _ := s.pool.Query(ctx, `SELECT `+rollbackColumns+` FROM rollbacks WHERE cluster_id = $1
		ORDER BY created_at DESC, id DESC LIMIT 1`, clusterID)
	rollback, err := pgx.CollectExactlyOneRow(rows, scanRollback)
	if errors.Is(err, pgx.ErrNoRows) {
		return Rollback{}, ErrNoRollback
	}
	return rollback, err
}

// RollbackStatus returns where the rollback is, or ErrRunNotFound.
func (s *Store) RollbackStatus(ctx context.Context, id uuid.UUID) (RunStatus, error) {
	var status RunStatus
	err := s.pool.QueryRow(ctx, `SELECT status FROM rollbacks WHERE id = $1`, id).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrRunNotFound
	}
	return status, err
}

// RollbackLogs returns up to limit lines of the rollback's log, oldest first, starting after the line with ID after.
func (s *Store) RollbackLogs(ctx context.Context, id uuid.UUID, after int64, limit int) ([]runlog.Line, error) {
	return rollbackLogTable.Read(ctx, s.pool, id, after, limit)
}

// beginRollback marks the rollback as running and returns its cluster, or errRunGone.
func (s *Store) beginRollback(ctx context.Context, id uuid.UUID) (uuid.UUID, error) {
	var clusterID uuid.UUID
	err := s.pool.QueryRow(ctx, `UPDATE rollbacks SET status = 'running', started_at = coalesce(started_at, now())
		WHERE id = $1 RETURNING cluster_id`, id).Scan(&clusterID)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, errRunGone
	}
	return clusterID, err
}

// recorded is a change a setup stage made on a node, and where it's recorded.
type recorded struct {
	runID  uuid.UUID
	stage  string
	change Change
}

// toUndo returns each node's changes from every setup of the cluster, newest first: the latest setup's last change
// first. Each one undone is dropped from the record as it goes, so a retry undoes only what's left.
func (s *Store) toUndo(ctx context.Context, clusterID uuid.UUID) (map[uuid.UUID][]recorded, error) {
	rows, _ := s.pool.Query(ctx, `SELECT st.run_id, st.node_id, st.stage, st.changes FROM setup_stages st
		JOIN setup_runs r ON r.id = st.run_id WHERE r.cluster_id = $1 ORDER BY r.created_at DESC, r.id DESC, st.position DESC`, clusterID)
	undo := map[uuid.UUID][]recorded{}
	var runID, nodeID uuid.UUID
	var stage string
	var changes []Change
	_, err := pgx.ForEachRow(rows, []any{&runID, &nodeID, &stage, &changes}, func() error {
		for _, c := range slices.Backward(changes) {
			undo[nodeID] = append(undo[nodeID], recorded{runID, stage, c})
		}
		changes = nil
		return nil
	})
	return undo, err
}

// dropUndone removes an undone change from its stage's record. Changes are undone newest first, so it's the last.
func (s *Store) dropUndone(ctx context.Context, nodeID uuid.UUID, r recorded) error {
	_, err := s.pool.Exec(ctx, `UPDATE setup_stages SET changes = changes - (jsonb_array_length(changes) - 1)
		WHERE run_id = $1 AND node_id = $2 AND stage = $3 AND jsonb_array_length(changes) > 0`, r.runID, nodeID, r.stage)
	return err
}

// finishRollback marks the rollback done, removing the cluster's setups, or failed with failure, and completes its
// job, in one transaction.
func (s *Store) finishRollback(ctx context.Context, job *river.Job[RollbackArgs], clusterID uuid.UUID, failure string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	status, errText := RunDone, (*string)(nil)
	if failure != "" {
		status, errText = RunFailed, &failure
	} else if _, err := tx.Exec(ctx, `DELETE FROM setup_runs WHERE cluster_id = $1`, clusterID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE rollbacks SET status = $2, error = $3, finished_at = now() WHERE id = $1`, job.Args.RollbackID, status, errText); err != nil {
		return err
	}
	if _, err := river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, job); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// failRollback marks the rollback failed, with what stopped it.
func (s *Store) failRollback(ctx context.Context, id uuid.UUID, message string) error {
	_, err := s.pool.Exec(ctx, `UPDATE rollbacks SET status = 'failed', error = $2, finished_at = now() WHERE id = $1`, id, message)
	return err
}

// RollbackArgs is the job that works one rollback.
type RollbackArgs struct {
	RollbackID uuid.UUID `json:"rollbackId"`
}

func (RollbackArgs) Kind() string { return "setup-rollback" }

// InsertOpts gives a rollback two more tries after a database error. A retry undoes only the changes left.
func (RollbackArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 3} }

// RollbackWorker works rollbacks: it undoes each node's changes, newest first, and once every node's are undone,
// removes the cluster's setups.
type RollbackWorker struct {
	river.WorkerDefaults[RollbackArgs]
	store    *Store
	clusters ClusterGetter
	keys     SignerSource
	dial     dialFunc
}

// NewRollbackWorker returns a RollbackWorker that records rollbacks in store.
func NewRollbackWorker(store *Store, clusters ClusterGetter, keys SignerSource) *RollbackWorker {
	return &RollbackWorker{store: store, clusters: clusters, keys: keys, dial: dialSSH}
}

// Timeout leaves a minute beyond the nodes' own limit, which they share since they run in parallel.
func (w *RollbackWorker) Timeout(*river.Job[RollbackArgs]) time.Duration {
	return nodeTimeout + time.Minute
}

// Work undoes the changes left on each node, and records how it went.
func (w *RollbackWorker) Work(ctx context.Context, job *river.Job[RollbackArgs]) error {
	clusterID, err := w.store.beginRollback(ctx, job.Args.RollbackID)
	if errors.Is(err, errRunGone) {
		return nil
	}
	if err != nil {
		return w.retryOrFail(ctx, job, err)
	}
	c, err := w.clusters.Get(ctx, clusterID)
	if errors.Is(err, clusters.ErrNotFound) {
		return nil
	}
	if err != nil {
		return w.retryOrFail(ctx, job, err)
	}
	log := rollbackLogTable.Writer(ctx, w.store.pool, job.Args.RollbackID)
	if job.Attempt > 1 {
		log(uuid.Nil, runlog.Info, fmt.Sprintf("Trying again, from where it stopped: attempt %d of %d.", job.Attempt, job.MaxAttempts))
	}
	signer, err := w.keys.Signer(ctx)
	if err != nil {
		message := fmt.Sprintf("Velrod couldn't read its SSH key: %v.", err)
		log(uuid.Nil, runlog.Error, message)
		return w.giveUp(ctx, job, message)
	}
	known, err := nodes.HostKeys(ctx, w.store.pool, c.ID)
	if err != nil {
		return w.retryOrFail(ctx, job, err)
	}
	undo, err := w.store.toUndo(ctx, c.ID)
	if err != nil {
		return w.retryOrFail(ctx, job, err)
	}

	var names []string
	for _, n := range c.Nodes {
		if len(undo[n.ID]) > 0 {
			names = append(names, n.Name)
		}
	}
	if len(names) == 0 {
		log(uuid.Nil, runlog.Info, "Setup changed nothing on the nodes, so there's nothing to undo.")
	} else {
		log(uuid.Nil, runlog.Info, fmt.Sprintf("Rolling setup back on %s.", joinAnd(names)))
	}
	var mu sync.Mutex
	var failed []string
	var storeErr error
	var wg sync.WaitGroup
	for _, n := range c.Nodes {
		if len(undo[n.ID]) == 0 {
			continue
		}
		wg.Go(func() {
			ok, err := w.rollBackNode(ctx, n, signer, known[n.ID], undo[n.ID], log)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				storeErr = err
			} else if !ok {
				failed = append(failed, n.Name)
			}
		})
	}
	wg.Wait()
	if err := firstErr(ctx.Err(), storeErr); err != nil {
		return w.retryOrFail(ctx, job, err)
	}

	failure := ""
	if len(failed) > 0 {
		failure = fmt.Sprintf("Rollback failed on %s.", joinAnd(inOrder(c, failed)))
		log(uuid.Nil, runlog.Error, failure)
	} else {
		log(uuid.Nil, runlog.Success, "Finished: every node is as it was before setup, and the setup is removed.")
	}
	if err := w.store.finishRollback(ctx, job, c.ID, failure); err != nil {
		return w.retryOrFail(ctx, job, err)
	}
	slog.Info("rolled setup back", "cluster", c.Name, "rollback", job.Args.RollbackID, "failed", len(failed))
	return nil
}

// rollBackNode undoes the node's changes, newest first, dropping each from the record once it's undone, until one
// fails. It reports whether they all were, and an error only when it couldn't record it.
func (w *RollbackWorker) rollBackNode(ctx context.Context, n nodes.Node, signer ssh.Signer, known ssh.PublicKey, changes []recorded,
	log runlog.Logger) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, nodeTimeout)
	defer cancel()
	nodeLog := func(level runlog.Level, message string) { log(n.ID, level, message) }
	target := remote.Target{Address: n.Address, Port: n.SSHPort, User: n.SSHUser}

	nodeLog(runlog.Info, fmt.Sprintf("Connecting to %s on port %d as %s.", target.Address, target.Port, target.User))
	conn, err := connect(ctx, w.dial, target, signer, known, nodeLog)
	if err != nil {
		nodeLog(runlog.Error, sentence(err))
		return false, nil
	}
	defer conn.close()

	nodeLog(runlog.Info, fmt.Sprintf("Undoing %s, newest first.", plural(len(changes), "change", "changes")))
	u := &undoer{node: conn}
	for len(changes) > 0 {
		batch := nextBatch(changes)
		if err := u.undo(ctx, batch); err != nil {
			nodeLog(runlog.Error, sentence(err))
			return false, nil
		}
		for _, r := range batch {
			nodeLog(runlog.Info, r.change.Undone())
			if err := w.store.dropUndone(ctx, n.ID, r); err != nil {
				return false, err
			}
		}
		changes = changes[len(batch):]
	}
	nodeLog(runlog.Success, "Rolled back: the node is as it was before setup.")
	return true, nil
}

func (w *RollbackWorker) retryOrFail(ctx context.Context, job *river.Job[RollbackArgs], err error) error {
	if job.Attempt < job.MaxAttempts {
		return err
	}
	message := fmt.Sprintf("Velrod couldn't finish the rollback: %v.", err)
	rollbackLogTable.Writer(ctx, w.store.pool, job.Args.RollbackID)(uuid.Nil, runlog.Error, message)
	return w.giveUp(ctx, job, message)
}

func (w *RollbackWorker) giveUp(ctx context.Context, job *river.Job[RollbackArgs], message string) error {
	if err := w.store.failRollback(ctx, job.Args.RollbackID, message); err != nil {
		return err
	}
	return river.JobCancel(errors.New(message))
}

// undoKind groups changes that are undone together: packages in one apt command, so apt sees what depends on what.
func undoKind(c Change) string {
	switch {
	case c.Kind == ChangePackage && c.Previous == "":
		return "purge"
	case c.Kind == ChangePackage, c.Kind == ChangePackageRemoved:
		return "reinstall"
	case c.Kind == ChangePackageHeld:
		return "unhold"
	}
	return ""
}

// nextBatch is the changes undone together next: a run of changes of one groupable kind, or a single change.
func nextBatch(changes []recorded) []recorded {
	kind := undoKind(changes[0].change)
	if kind == "" {
		return changes[:1]
	}
	end := 1
	for end < len(changes) && undoKind(changes[end].change) == kind {
		end++
	}
	return changes[:end]
}

// undoer undoes changes on a node.
type undoer struct {
	*node
	// updated is whether apt's package lists were updated, which reinstalling needs once
	updated bool
}

// Where systemd reads unit files from, which it reloads after one is put back or removed
var unitDirs = []string{"/etc/systemd/system", "/usr/local/lib/systemd/system", "/usr/lib/systemd/system", "/lib/systemd/system"}

func (u *undoer) undo(ctx context.Context, batch []recorded) error {
	var names []string
	for _, r := range batch {
		names = append(names, r.change.Name)
	}
	switch c := batch[0].change; undoKind(c) {
	case "unhold":
		return u.change(ctx, "apt-mark unhold "+strings.Join(names, " "), "")
	case "purge":
		return u.purge(ctx, names)
	case "reinstall":
		if !u.updated {
			if err := u.change(ctx, aptGet+" update", ""); err != nil {
				return err
			}
			u.updated = true
		}
		var versions []string
		for _, r := range batch {
			versions = append(versions, r.change.Name+"="+r.change.Previous)
		}
		return u.change(ctx, aptGet+" install --allow-downgrades "+strings.Join(versions, " "), "")
	}

	switch c := batch[0].change; c.Kind {
	case ChangeFile:
		if c.Backup == "" {
			if err := u.change(ctx, "rm -f "+shellQuote(c.Path), ""); err != nil {
				return err
			}
		} else {
			if _, kept, err := u.read(ctx, "test -e "+shellQuote(c.Backup)); err != nil {
				return err
			} else if !kept {
				return fmt.Errorf("the copy of %s setup kept, %s, is gone, so it can't be put back", c.Path, c.Backup)
			}
			if err := u.change(ctx, "mv -f "+shellQuote(c.Backup)+" "+shellQuote(c.Path), ""); err != nil {
				return err
			}
		}
		if slices.Contains(unitDirs, path.Dir(c.Path)) {
			return u.change(ctx, "systemctl daemon-reload", "")
		}
		return nil
	case ChangeRelease:
		// Its binaries go from under a containerd that's running, which stops first
		if c.Name == "containerd" {
			if _, active, err := u.read(ctx, "systemctl is-active --quiet containerd"); err != nil {
				return err
			} else if active {
				if err := u.change(ctx, "systemctl stop containerd", ""); err != nil {
					return err
				}
			}
		}
		quoted := make([]string, len(c.Files))
		for i, f := range c.Files {
			quoted[i] = shellQuote(f)
		}
		if c.Backup == "" {
			return u.change(ctx, "rm -f "+strings.Join(quoted, " "), "")
		}
		// The ones it replaced come back; the rest were new
		return u.change(ctx, "for f in "+strings.Join(quoted, " ")+`; do if [ -e "$f`+c.Backup+`" ]; then mv -f "$f`+c.Backup+`" "$f"; else rm -f "$f"; fi; done`, "")
	case ChangeService:
		return u.change(ctx, "systemctl disable --now "+c.Name, "")
	}
	return fmt.Errorf("Velrod doesn't know how to undo a change of kind %q", batch[0].change.Kind)
}

// purge purges packages setup installed. apt would also remove whatever depends on them, so it's asked first, and
// nothing that setup didn't install goes.
func (u *undoer) purge(ctx context.Context, names []string) error {
	out, ok, err := u.read(ctx, "apt-get -s -q purge "+strings.Join(names, " "))
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("apt can't purge %s: %s", joinAnd(names), lastLine(out))
	}
	ours := map[string]bool{}
	for _, name := range names {
		ours[baseName(name)] = true
	}
	var others []string
	for line := range strings.SplitSeq(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && (fields[0] == "Purg" || fields[0] == "Remv") && !ours[baseName(fields[1])] {
			others = append(others, fields[1])
		}
	}
	if len(others) > 0 {
		return fmt.Errorf("purging %s would also remove %s, which setup didn't install; remove what needs them first, or keep them", joinAnd(names), joinAnd(others))
	}
	return u.change(ctx, aptGet+" purge "+strings.Join(names, " "), "")
}

// baseName is a package's name without its architecture, which dpkg and apt add to some
func baseName(name string) string {
	base, _, _ := strings.Cut(name, ":")
	return base
}

func lastLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// Undone says what undoing the change did, in a sentence.
func (c Change) Undone() string {
	switch c.Kind {
	case ChangeFile:
		if c.Backup != "" {
			return fmt.Sprintf("Put back the %s from before setup.", c.Path)
		}
		return fmt.Sprintf("Removed %s.", c.Path)
	case ChangePackage:
		if c.Previous != "" {
			return fmt.Sprintf("Put %s back to %s.", c.Name, c.Previous)
		}
		return fmt.Sprintf("Purged %s %s.", c.Name, c.Value)
	case ChangePackageRemoved:
		return fmt.Sprintf("Reinstalled %s %s.", c.Name, c.Previous)
	case ChangePackageHeld:
		return fmt.Sprintf("Released the hold on %s.", c.Name)
	case ChangeRelease:
		if c.Previous != "" {
			return fmt.Sprintf("Put %s %s back, in place of %s.", c.Name, c.Previous, c.Value)
		}
		return fmt.Sprintf("Removed %s %s: %s.", c.Name, c.Value, filesList(c.Files))
	case ChangeService:
		return fmt.Sprintf("Turned %s off.", c.Name)
	}
	return string(c.Kind)
}
