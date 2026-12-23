package setup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/apt"
	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/precheck"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/rollback"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

// StartRollback queues a rollback of the cluster's setup. It returns what startRollback does, and ErrClusterNotFound
// for an unknown cluster.
func (s *Store) StartRollback(ctx context.Context, clusterID uuid.UUID) (rollback.Rollback, error) {
	return s.startRollback(ctx, func(tx pgx.Tx) (scope.Scope, scope.Busy, error) { return scope.LockCluster(ctx, tx, clusterID) })
}

// StartNodeRollback queues a rollback of a node's own setup, as it joined a cluster that's set up: Velrod drains it
// from the control plane, undoes what its setup changed on it, kubeadm join first, then deletes its Node, as kubeadm's
// docs remove a node. Other nodes' rollbacks go side by side. It returns what startRollback does, and ErrNodeNotFound
// for an unknown node.
func (s *Store) StartNodeRollback(ctx context.Context, nodeID uuid.UUID) (rollback.Rollback, error) {
	return s.startRollback(ctx, func(tx pgx.Tx) (scope.Scope, scope.Busy, error) { return scope.LockNode(ctx, tx, nodeID) })
}

// startRollback queues a rollback of the setup of the scope lock locks. It returns ErrNoRun when it has no setup of its
// own, and scope.ErrChecking, ErrSettingUp or ErrRollingBack while a run it sees waits or runs.
func (s *Store) startRollback(ctx context.Context, lock func(pgx.Tx) (scope.Scope, scope.Busy, error)) (rollback.Rollback, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return rollback.Rollback{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	sc, busy, err := lock(tx)
	if err != nil {
		return rollback.Rollback{}, err
	}
	if err := busy.Err(); err != nil {
		return rollback.Rollback{}, err
	}
	if err := sc.Leaving(ctx, tx); err != nil {
		return rollback.Rollback{}, err
	}
	var setUp bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM setup_runs WHERE `+scope.Own+`)`, sc.Args()...).Scan(&setUp); err != nil {
		return rollback.Rollback{}, err
	}
	if !setUp {
		return rollback.Rollback{}, ErrNoRun
	}
	r, err := rollback.Insert(ctx, tx, sc, rollback.StepSetup, false, false)
	if err != nil {
		return rollback.Rollback{}, err
	}
	if _, err := s.jobs.InsertTx(ctx, tx, RollbackArgs{RollbackID: r.ID}, nil); err != nil {
		return rollback.Rollback{}, err
	}
	return r, tx.Commit(ctx)
}

// recorded is a change a setup stage made on a node, and where it's recorded.
type recorded struct {
	runID  uuid.UUID
	stage  string
	change Change
	// covered is whether an older change undoes what this one did, as setup's install of a package does an upgrade's
	// of it, so this one needs no undoing of its own
	covered bool
}

// toUndo returns each node's changes from every setup of the cluster, its nodes' own included, newest first: the
// latest setup's last change first. Each one undone is dropped from the record as it goes, so a retry undoes only
// what's left.
func (s *Store) toUndo(ctx context.Context, clusterID uuid.UUID) (map[uuid.UUID][]recorded, error) {
	return s.undoWhere(ctx, `r.cluster_id = $1`, clusterID)
}

func (s *Store) undoWhere(ctx context.Context, where string, id uuid.UUID) (map[uuid.UUID][]recorded, error) {
	rows, _ := s.pool.Query(ctx, `SELECT st.run_id, st.node_id, st.stage, st.changes FROM setup_stages st
		JOIN setup_runs r ON r.id = st.run_id WHERE `+where+` ORDER BY r.created_at DESC, r.id DESC, st.position DESC`, id)
	undo := map[uuid.UUID][]recorded{}
	var runID, nodeID uuid.UUID
	var stage string
	var changes []Change
	_, err := pgx.ForEachRow(rows, []any{&runID, &nodeID, &stage, &changes}, func() error {
		// Every node a setup reached has an entry, without changes once they're all undone
		if _, ok := undo[nodeID]; !ok {
			undo[nodeID] = nil
		}
		for _, c := range slices.Backward(changes) {
			undo[nodeID] = append(undo[nodeID], recorded{runID: runID, stage: stage, change: c})
		}
		changes = nil
		return nil
	})
	for _, list := range undo {
		coverPackages(list)
	}
	return undo, err
}

// coverPackages marks the package changes, newest first, that an older one of the same package covers: undoing the
// oldest removes the package, or puts back the version from before setup, whatever came after it. Putting back each
// version in between would need the apt repository it came from, which an upgrade moved on.
func coverPackages(list []recorded) {
	oldest := map[string]int{}
	for i, r := range list {
		if r.change.Kind == ChangePackage {
			oldest[r.change.Name] = i
		}
	}
	for i := range list {
		if c := list[i].change; c.Kind == ChangePackage && oldest[c.Name] != i {
			list[i].covered = true
		}
	}
}

// undone says what undoing the change did.
func (r recorded) undone() string {
	if r.covered {
		return fmt.Sprintf("Left %s %s to an older change below, which puts the package back as it was before setup.", r.change.Name, r.change.Value)
	}
	return r.change.Undone()
}

// dropUndone removes an undone change from its stage's record. Changes are undone newest first, so it's the last.
func (s *Store) dropUndone(ctx context.Context, nodeID uuid.UUID, r recorded) error {
	_, err := s.pool.Exec(ctx, `UPDATE setup_stages SET changes = changes - (jsonb_array_length(changes) - 1)
		WHERE run_id = $1 AND node_id = $2 AND stage = $3 AND jsonb_array_length(changes) > 0`, r.runID, nodeID, r.stage)
	return err
}

// finishRollback marks the rollback done, removing the setups it rolled back, the cluster's, or a node's own and its
// stages in the cluster's, or failed with failure, and completes its job, in one transaction. One done on the way to
// deleting the cluster, or removing the node, goes on with deleteNext.
func (s *Store) finishRollback(ctx context.Context, job *river.Job[RollbackArgs], r rollback.Rollback, failure string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	sc := r.Scope()
	switch {
	case failure != "":
	case r.Step == rollback.StepUpgrade:
		// Restoring the nodes removed the upgrade already
	case r.Step == rollback.StepGateway:
		if _, err := tx.Exec(ctx, `UPDATE gateways SET wanted = false, changed_at = now(), revision = NULL WHERE cluster_id = $1`, sc.Cluster); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM gateway_nodes WHERE cluster_id = $1`, sc.Cluster); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM setup_runs WHERE cluster_id = $1 AND kind = 'gateway'`, sc.Cluster); err != nil {
			return err
		}
	default:
		// A cluster's setup goes with every upgrade since, so its version is the one it was set up at again
		if _, err := tx.Exec(ctx, `UPDATE clusters SET kubernetes_version = substring(first.from_release from '^[0-9]+\.[0-9]+')
			FROM (SELECT from_release FROM setup_runs WHERE cluster_id = $1 AND kind = 'upgrade' AND $2::uuid IS NULL
				ORDER BY created_at, id LIMIT 1) first
			WHERE id = $1`, sc.Args()...); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM setup_stages st USING setup_runs r
			WHERE r.id = st.run_id AND r.cluster_id = $1 AND ($2::uuid IS NULL OR st.node_id = $2)`, sc.Args()...); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM setup_runs WHERE `+scope.Own, sc.Args()...); err != nil {
			return err
		}
		// The cluster went with its setup, and its gateway with it
		if _, err := tx.Exec(ctx, `DELETE FROM gateways WHERE cluster_id = $1 AND $2::uuid IS NULL`, sc.Args()...); err != nil {
			return err
		}
	}
	if err := rollback.Finish(ctx, tx, job.Args.RollbackID, failure); err != nil {
		return err
	}
	if _, err := river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, job); err != nil {
		return err
	}
	if failure == "" && r.Step == rollback.StepUpgrade {
		jobs, err := river.ClientFromContextSafely[pgx.Tx](ctx)
		if err != nil {
			return err
		}
		if err := putGatewayBack(actor.With(ctx, r.RequestedBy), tx, jobs, sc.Cluster); err != nil {
			return err
		}
	}
	if failure == "" && r.ThenDelete {
		// The next rollback goes on with what this one's requester asked for
		return deleteNext(actor.With(ctx, r.RequestedBy), tx, sc)
	}
	return tx.Commit(ctx)
}

// deleteNext goes on deleting what sc covers once its setup is rolled back, and commits tx: it queues the rollback of
// its checks, undoing their fixes, which deletes it once it's done, or deletes it now when no checks could have fixed it.
func deleteNext(ctx context.Context, tx pgx.Tx, sc scope.Scope) error {
	var checked bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM precheck_runs WHERE `+scope.Sees+`)`, sc.Args()...).Scan(&checked); err != nil {
		return err
	}
	if !checked {
		if err := sc.Delete(ctx, tx); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	next, err := rollback.Insert(ctx, tx, sc, rollback.StepChecks, true, true)
	if err != nil {
		return err
	}
	// The client working this job queues the next: the worker's store has none, as it's made before the client
	jobs, err := river.ClientFromContextSafely[pgx.Tx](ctx)
	if err != nil {
		return err
	}
	if _, err := jobs.InsertTx(ctx, tx, precheck.RollbackArgs{RollbackID: next.ID}, nil); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// RollbackArgs is the job that works one rollback.
type RollbackArgs struct {
	RollbackID uuid.UUID `json:"rollbackId"`
	// UpgradeID is the upgrade a rollback of one restores, which its retries look for, rather than the latest
	UpgradeID uuid.UUID `json:"upgradeId,omitzero"`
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

// Timeout leaves a minute beyond the nodes' own limit, which they share since they run in parallel, and a node leaving a
// cluster that stays up, rolled back on its own or as one Velrod connected is, takes as long again to drain first.
func (w *RollbackWorker) Timeout(*river.Job[RollbackArgs]) time.Duration {
	return drainTimeout + nodeTimeout + time.Minute
}

// Work undoes the changes left on each node, and records how it went. A bug in it fails the run as an error would, rather than leave it unfinished.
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
	log := rollback.LogTable.Writer(ctx, w.store.pool, job.Args.RollbackID)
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
	if r.NodeID != nil {
		return w.workNode(ctx, job, r, c, signer, known, log)
	}
	if r.Step == rollback.StepUpgrade {
		return w.restore(ctx, job, r, c, signer, known, log)
	}
	if r.Step == rollback.StepGateway {
		return w.closeGateway(ctx, job, r, c, signer, known[c.Nodes[0].ID], log)
	}
	undo, err := w.store.toUndo(ctx, c.ID)
	if err != nil {
		return w.retryOrFail(ctx, job, err)
	}

	// What a node has left: changes to undo, or in a connected cluster, which stays up, leaving it, which a worker
	// whose changes are all undone may not have finished, as when deleting its Node failed. The nodes a connected
	// cluster came with never leave it, whatever upgrades changed on them.
	pending := func(n nodes.Node) bool {
		if c.Connected {
			_, reached := undo[n.ID]
			return reached && !n.Connected
		}
		return len(undo[n.ID]) > 0
	}
	var names []string
	for _, n := range c.Nodes {
		if pending(n) {
			names = append(names, n.Name)
		}
	}
	if len(names) == 0 {
		log(uuid.Nil, runlog.Info, "Setup changed nothing on the nodes, so there's nothing to undo.")
	} else {
		log(uuid.Nil, runlog.Info, fmt.Sprintf("Rolling setup back on %s.", prose.JoinAnd(names)))
	}
	if c.Connected {
		// The cluster stays up without Velrod, so what Velrod put in it for public traffic goes first
		if failure, err := w.closeConnected(ctx, c, signer, known[c.Nodes[0].ID], log); err != nil {
			return w.retryOrFail(ctx, job, err)
		} else if failure != "" {
			log(uuid.Nil, runlog.Error, failure)
			if err := w.store.finishRollback(ctx, job, r, failure); err != nil {
				return w.retryOrFail(ctx, job, err)
			}
			return nil
		}
	}
	rollBack := func(n nodes.Node) (bool, error) { return w.rollBackNode(ctx, n, signer, known[n.ID], undo[n.ID], log) }
	if c.Connected {
		// A connected cluster stays up: each node leaves it as kubeadm removes one, through its control plane, listed first
		rollBack = func(n nodes.Node) (bool, error) {
			failure, err := w.removeNode(ctx, c, c.Nodes[0], n, signer, known, undo[n.ID], log)
			if failure != "" {
				log(n.ID, runlog.Error, failure)
			}
			return failure == "", err
		}
	}
	var mu sync.Mutex
	var failed []string
	var storeErr error
	// A bug on one node fails the job, rather than crash the worker
	var wg jobs.Group
	for _, n := range c.Nodes {
		if !pending(n) {
			continue
		}
		wg.Go(func() {
			ok, err := rollBack(n)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				storeErr = err
			} else if !ok {
				failed = append(failed, n.Name)
			}
		})
	}
	bug := wg.Wait()
	if err := firstErr(ctx.Err(), storeErr, bug); err != nil {
		return w.retryOrFail(ctx, job, err)
	}

	if c.Connected && len(failed) == 0 {
		w.removeUpgradeBackups(ctx, c, undo, signer, known, log)
	}

	failure := ""
	if len(failed) > 0 {
		failure = fmt.Sprintf("Rollback failed on %s.", prose.JoinAnd(inOrder(c, failed)))
		log(uuid.Nil, runlog.Error, failure)
		if r.ThenDelete {
			log(uuid.Nil, runlog.Info, "The cluster stays. Deleting it again carries on from where this stopped.")
		}
	} else {
		log(uuid.Nil, runlog.Success, "Finished: the nodes setup changed are as they were before it, and the setup is removed.")
		if r.ThenDelete {
			log(uuid.Nil, runlog.Info, "Deleting the cluster next: first its node checks roll back, undoing the fixes they ran.")
		}
	}
	if err := w.store.finishRollback(ctx, job, r, failure); err != nil {
		return w.retryOrFail(ctx, job, err)
	}
	slog.Info("rolled setup back", "cluster", c.Name, "rollback", job.Args.RollbackID, "failed", len(failed))
	return nil
}

// drainTimeout bounds draining a node, past which the Pods that wouldn't leave, as a PodDisruptionBudget can keep
// them, are what the rollback fails on
const drainTimeout = 5 * time.Minute

// rollBackNode undoes the node's changes, newest first, dropping each from the record once it's undone, until one
// fails. It reports whether they all were, and an error only when it couldn't record it.
func (w *RollbackWorker) rollBackNode(ctx context.Context, n nodes.Node, signer ssh.Signer, known ssh.PublicKey, changes []recorded,
	log runlog.Logger) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, nodeTimeout)
	defer cancel()
	nodeLog := func(level runlog.Level, message string) { log(n.ID, level, message) }
	target := targetOf(n)

	nodeLog(runlog.Info, fmt.Sprintf("Connecting to %s on port %d as %s.", target.Address, target.Port, target.User))
	conn, err := connect(ctx, w.dial, target, signer, known, nodeLog)
	if err != nil {
		nodeLog(runlog.Error, prose.Sentence(err))
		return false, nil
	}
	defer conn.close()

	nodeLog(runlog.Info, fmt.Sprintf("Undoing %s, newest first.", prose.Plural(len(changes), "change", "changes")))
	u := &undoer{node: conn}
	for len(changes) > 0 {
		batch := nextBatch(changes)
		if err := u.undo(ctx, batch); err != nil {
			nodeLog(runlog.Error, prose.Sentence(err))
			return false, nil
		}
		for _, r := range batch {
			nodeLog(runlog.Info, r.undone())
			// Even when the worker is stopping or time is up, or the next try would undo it again
			record, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			err := w.store.dropUndone(record, n.ID, r)
			cancel()
			if err != nil {
				return false, err
			}
		}
		changes = changes[len(batch):]
	}
	nodeLog(runlog.Success, "Rolled back: the node is as it was before setup.")
	return true, nil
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
	rollback.LogTable.Writer(ctx, w.store.pool, job.Args.RollbackID)(uuid.Nil, runlog.Error, message)
	return w.giveUp(ctx, job, message)
}

func (w *RollbackWorker) giveUp(ctx context.Context, job *river.Job[RollbackArgs], message string) error {
	if err := rollback.Fail(ctx, w.store.pool, job.Args.RollbackID, message); err != nil {
		return err
	}
	return river.JobCancel(errors.New(message))
}

// undoKind groups changes that are undone together: packages in one apt command, so apt sees what depends on what,
// and those an older change covers, which need nothing of their own.
func undoKind(r recorded) string {
	switch c := r.change; {
	case r.covered:
		return "covered"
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
	kind := undoKind(changes[0])
	if kind == "" {
		return changes[:1]
	}
	end := 1
	for end < len(changes) && undoKind(changes[end]) == kind {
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
	switch undoKind(batch[0]) {
	case "covered":
		return nil
	case "unhold":
		return u.change(ctx, apt.WaitForLock("apt-mark unhold "+strings.Join(names, " ")), "")
	case "purge":
		var kept []string
		for _, r := range batch {
			kept = append(kept, r.change.Files...)
		}
		return u.purge(ctx, names, kept)
	case "reinstall":
		if !u.updated {
			if err := u.change(ctx, apt.Update, ""); err != nil {
				return err
			}
			u.updated = true
		}
		var versions []string
		for _, r := range batch {
			versions = append(versions, r.change.Name+"="+r.change.Previous)
		}
		return u.change(ctx, apt.Get+" install --allow-downgrades "+strings.Join(versions, " "), "")
	}

	switch c := batch[0].change; c.Kind {
	case ChangeFile:
		if err := u.removeOrPutBack(ctx, c.Path, c.Backup); err != nil {
			return err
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
		if c.Backup == "" {
			return u.change(ctx, "rm -f "+quoteAll(c.Files), "")
		}
		// The ones it replaced come back; the rest were new
		return u.change(ctx, "for f in "+quoteAll(c.Files)+`; do if [ -e "$f`+c.Backup+`" ]; then mv -f "$f`+c.Backup+`" "$f"; else rm -f "$f"; fi; done`, "")
	case ChangeService:
		return u.change(ctx, "systemctl disable --now "+c.Name, "")
	case ChangeDirectory:
		// What setup wrote in it went first, being newer, so anything left is someone else's, and stays
		out, exists, err := u.read(ctx, "find "+remote.Quote(c.Path)+" -mindepth 1 -maxdepth 1 -print -quit")
		if err != nil || !exists {
			return err
		}
		if left := strings.TrimSpace(out); left != "" {
			return fmt.Errorf("%s isn't empty: setup made it, and %s has been put in it since; move that out, then roll back again", c.Path, left)
		}
		return u.change(ctx, "rmdir "+remote.Quote(c.Path), "")
	case ChangeKubeconfig:
		if err := u.removeOrPutBack(ctx, c.Path, c.Backup); err != nil {
			return err
		}
		// kubectl caches what it learns of the cluster there; anything else is someone else's, and keeps the directory
		for _, dir := range c.Files {
			cmd := "rm -rf " + remote.Quote(dir+"/cache") + " && if [ -d " + remote.Quote(dir) + " ]; then rmdir --ignore-fail-on-non-empty " + remote.Quote(dir) + "; fi"
			if err := u.change(ctx, cmd, ""); err != nil {
				return err
			}
		}
		return nil
	case ChangeRuntimeData:
		return u.removeRuntimeData(ctx, c)
	case ChangeBackup:
		// The directories made for it go too, once nothing else is in them
		cmd := "rm -rf " + remote.Quote(c.Path)
		for _, dir := range slices.Backward(c.Files) {
			cmd += " && if [ -d " + remote.Quote(dir) + " ]; then rmdir --ignore-fail-on-non-empty " + remote.Quote(dir) + "; fi"
		}
		return u.change(ctx, cmd, "")
	case ChangeUpgrade, ChangeObserver, ChangeAddOn:
		return nil
	case ChangeControlPlane, ChangeJoin:
		return u.resetNode(ctx, c)
	case ChangePodNetwork:
		// The cluster's data goes when the control plane is reset next, so while the API server doesn't answer, so be it
		if _, up, err := u.read(ctx, kubectl+" get --raw /readyz"); err != nil || !up {
			if err == nil {
				u.log(runlog.Info, fmt.Sprintf("The API server doesn't answer, so %s goes with the cluster's data when the control plane is reset.", c.Name))
			}
			return err
		}
		// Without waiting: a Pod on a worker whose kubelet is reset at the same time never says it stopped, and the reset clears the data anyway
		return u.change(ctx, kubectl+" delete --ignore-not-found --wait=false -f -", c.Manifest)
	}
	return fmt.Errorf("Velrod doesn't know how to undo a change of kind %q", batch[0].change.Kind)
}

// without is what of items isn't in kept.
func without(items, kept []string) []string {
	var out []string
	for _, item := range items {
		if !slices.Contains(kept, item) {
			out = append(out, item)
		}
	}
	return out
}

// removeRuntimeData stops the runtime, then removes the directories it keeps its data in, with everything in them. A
// container's filesystems mounted under them would go too, along with whatever of the node's they bind, so it stops
// while anything is.
func (u *undoer) removeRuntimeData(ctx context.Context, c Change) error {
	if _, active, err := u.read(ctx, "systemctl is-active --quiet "+c.Name); err != nil {
		return err
	} else if active {
		if err := u.change(ctx, "systemctl stop "+c.Name, ""); err != nil {
			return err
		}
	}
	out, ok, err := u.read(ctx, "cat /proc/self/mountinfo")
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("couldn't read what's mounted on the node")
	}
	for line := range strings.SplitSeq(out, "\n") {
		// The mount point is the fifth field; escaping its spaces leaves the directories it's under as they are
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		for _, dir := range c.Files {
			if fields[4] == dir || strings.HasPrefix(fields[4], dir+"/") {
				return fmt.Errorf("%s is still mounted, so containers still use %s's data; stop them, then roll back again", fields[4], c.Name)
			}
		}
	}
	return u.change(ctx, "rm -rf "+quoteAll(c.Files), "")
}

// resetNode undoes kubeadm init or join with kubeadm reset, then cleans up what reset leaves, as its docs say
// (kubernetes.io/docs/reference/setup-tools/kubeadm/kubeadm-reset, checked 2026-12-05): the iptables rules kube-proxy,
// the kubelet and the Pod network added, the kernel settings they changed, the images the cluster pulled, the Pod
// network's CNI files, links and routing rules, what they made and mounted, and the kubelet's slices for Pods. The Pods
// are gone by then, so nothing needs their network any more.
func (u *undoer) resetNode(ctx context.Context, c Change) error {
	if err := u.kubeadmReset(ctx, c.Path); err != nil {
		return err
	}
	if err := u.restoreSettings(ctx, c.Settings); err != nil {
		return err
	}
	if err := u.removeImages(ctx, c.Path, c.Images); err != nil {
		return err
	}
	// Records from before these were kept have none, so leave them; Links always has lo, but empty CNI can't be told from missing
	if c.Links != nil {
		if err := u.restoreNetwork(ctx, c); err != nil {
			return err
		}
	}
	if err := u.removePaths(ctx, c.Files); err != nil {
		return err
	}
	return u.stopPodSlices(ctx)
}

// kubeletSocketRead prints the runtime socket a node's kubelet uses, as kubeadm keeps it for the node: in
// instance-config.yaml since its NodeLocalCRISocket, in the kubelet's config, or on a node it set up before, in
// kubeadm-flags.env (kubernetes.io/docs/reference/setup-tools/kubeadm/kubeadm-init, checked 2026-12-09)
const kubeletSocketRead = `{ sed -n 's/^containerRuntimeEndpoint: *//p' /var/lib/kubelet/instance-config.yaml /var/lib/kubelet/config.yaml; ` +
	`sed -n 's/.*--container-runtime-endpoint=\([^ "]*\).*/\1/p' /var/lib/kubelet/kubeadm-flags.env; } 2>/dev/null | head -n 1`

// leave takes a node someone else set up out of its cluster, as kubeadm removes a node: kubeadm reset with the runtime
// socket its kubelet uses, or fallback when it says none, then what reset leaves that's the cluster's alone. What it
// was before it joined was never recorded, so its packages, runtime, settings, images and files stay as they are.
func (u *undoer) leave(ctx context.Context, fallback string) error {
	out, _, err := u.read(ctx, kubeletSocketRead)
	if err != nil {
		return err
	}
	socket := cmp.Or(strings.Trim(strings.TrimSpace(out), `"'`), fallback)
	if err := u.kubeadmReset(ctx, socket); err != nil {
		return err
	}
	return u.stopPodSlices(ctx)
}

// kubeadmReset runs kubeadm reset with the runtime at socket, then removes the iptables rules kube-proxy, the kubelet
// and the Pod network added, which reset leaves
func (u *undoer) kubeadmReset(ctx context.Context, socket string) error {
	if err := u.change(ctx, "kubeadm reset --force --cri-socket "+remote.Quote(socket)+" --cleanup-tmp-dir", ""); err != nil {
		return err
	}
	// Their chains are named KUBE-, FLANNEL-, CNI- and CILIUM_, as are the rules that lead to them; the rest stay
	return u.change(ctx, `for t in iptables ip6tables; do if command -v "$t-save" >/dev/null; then "$t-save" | grep -v -e KUBE- -e FLANNEL- -e CNI- -e CILIUM_ | "$t-restore"; fi; done`, "")
}

// stopPodSlices stops the kubelet's slices for Pods, which reset leaves; the Pods are gone by then
func (u *undoer) stopPodSlices(ctx context.Context) error {
	if _, active, err := u.read(ctx, "systemctl is-active --quiet kubepods.slice"); err != nil || !active {
		return err
	}
	return u.change(ctx, "systemctl stop kubepods.slice", "")
}

// restoreSettings puts the kernel settings back, one by one. The kernel lets some go only one way until it restarts,
// as kernel.unprivileged_bpf_disabled, so one that stays is said, rather than stopping the rollback.
func (u *undoer) restoreSettings(ctx context.Context, settings map[string]string) error {
	if len(settings) == 0 {
		return nil
	}
	var assignments []string
	for _, key := range slices.Sorted(maps.Keys(settings)) {
		assignments = append(assignments, key+"="+settings[key])
	}
	if err := u.change(ctx, "for s in "+quoteAll(assignments)+`; do sysctl -q -e -w "$s" || true; done`, ""); err != nil {
		return err
	}
	now, err := u.settings(ctx)
	if err != nil {
		return err
	}
	for _, key := range slices.Sorted(maps.Keys(settings)) {
		if value, ok := now[key]; ok && value != settings[key] {
			u.log(runlog.Info, fmt.Sprintf("%s stays %s until the node restarts: the kernel doesn't let it go back to %s.", key, value, settings[key]))
		}
	}
	return nil
}

// removeImages removes the images the runtime at socket holds that weren't there before, which are the cluster's.
func (u *undoer) removeImages(ctx context.Context, socket string, before []string) error {
	held, err := u.images(ctx, socket)
	if err != nil {
		return err
	}
	if pulled := without(held, before); len(pulled) > 0 {
		return u.change(ctx, crictl(socket)+" rmi "+strings.Join(pulled, " "), "")
	}
	return nil
}

// Routing tables a Pod network looks up through rules of its own: Cilium's for its proxy, IPsec and VTEP, as its docs
// list them (docs.cilium.io, system requirements, 1.20), and the local table, whose rule Cilium moves
var networkTables = []string{"local", "200", "202", "2004", "2005"}

// restoreNetwork removes the CNI files, virtual links and routing rules the Pod network added, and puts back the CNI
// configs and rules it moved: Cilium sets other CNI configs aside as .cilium_bak, and moves the local table's rule.
func (u *undoer) restoreNetwork(ctx context.Context, c Change) error {
	now, err := u.cniFiles(ctx)
	if err != nil {
		return err
	}
	var added []string
	for _, f := range without(now, c.CNI) {
		if kept, ok := strings.CutSuffix(f, ".cilium_bak"); ok && slices.Contains(c.CNI, kept) && !slices.Contains(now, kept) {
			if err := u.change(ctx, "mv -f "+remote.Quote(f)+" "+remote.Quote(kept), ""); err != nil {
				return err
			}
			continue
		}
		added = append(added, f)
	}
	if len(added) > 0 {
		if err := u.change(ctx, "rm -rf "+quoteAll(added), ""); err != nil {
			return err
		}
	}

	links, err := u.virtualLinks(ctx)
	if err != nil {
		return err
	}
	// Deleting one end of a veth takes the other with it
	if added := without(links, c.Links); len(added) > 0 {
		if err := u.change(ctx, "for l in "+quoteAll(added)+`; do if [ -e "/sys/class/net/$l" ]; then ip link delete "$l"; fi; done`, ""); err != nil {
			return err
		}
	}

	// A node always has rules, so a record without them is from before they were kept, and leaves them be
	if c.Rules == nil {
		return nil
	}
	rules, err := u.routingRules(ctx)
	if err != nil {
		return err
	}
	// The rules it moved come back before those it added go, so lookups never lose the local table
	for _, r := range without(c.Rules, rules) {
		if family, priority, spec, table := splitRule(r); table == "local" {
			if err := u.change(ctx, "ip "+family+" rule add priority "+priority+" "+spec, ""); err != nil {
				return err
			}
		}
	}
	for _, r := range without(rules, c.Rules) {
		family, priority, spec, table := splitRule(r)
		if !slices.Contains(networkTables, table) {
			continue
		}
		if err := u.change(ctx, "ip "+family+" rule del priority "+priority+" "+spec, ""); err != nil {
			return err
		}
		if table != "local" {
			if err := u.change(ctx, "ip "+family+" route flush table "+table, ""); err != nil {
				return err
			}
		}
	}
	return nil
}

// splitRule splits a rule as routingRules lists it, such as "-4 9:\tfrom all fwmark 0x200/0xf00 lookup 2004", into its
// family's flag, its priority, what it says, and the table it looks up.
func splitRule(r string) (family, priority, spec, table string) {
	family, rest, _ := strings.Cut(r, " ")
	priority, spec, _ = strings.Cut(rest, ":")
	spec = strings.TrimSpace(spec)
	fields := strings.Fields(spec)
	if i := slices.Index(fields, "lookup"); i >= 0 && i+1 < len(fields) {
		table = fields[i+1]
	}
	return family, priority, spec, table
}

// removeOrPutBack removes the file setup wrote at path, or puts back the one it replaced, kept at backup.
func (u *undoer) removeOrPutBack(ctx context.Context, path, backup string) error {
	if backup == "" {
		return u.change(ctx, "rm -f "+remote.Quote(path), "")
	}
	if _, kept, err := u.read(ctx, "test -e "+remote.Quote(backup)); err != nil {
		return err
	} else if !kept {
		return fmt.Errorf("the copy of %s setup kept, %s, is gone, so it can't be put back", path, backup)
	}
	return u.change(ctx, "mv -f "+remote.Quote(backup)+" "+remote.Quote(path), "")
}

// removePaths removes what the cluster made at paths, none of which were there before it, after unmounting whatever it
// mounted under them, deepest first, as Cilium does its cgroup2 at /run/cilium/cgroupv2.
func (u *undoer) removePaths(ctx context.Context, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	out, ok, err := u.read(ctx, "cat /proc/self/mountinfo")
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("couldn't read what's mounted on the node")
	}
	var mounts []string
	for line := range strings.SplitSeq(out, "\n") {
		// The mount point is the fifth field; escaping its spaces leaves the paths it's under as they are
		if fields := strings.Fields(line); len(fields) >= 5 && slices.ContainsFunc(paths, func(p string) bool {
			return fields[4] == p || strings.HasPrefix(fields[4], p+"/")
		}) {
			mounts = append(mounts, fields[4])
		}
	}
	if len(mounts) > 0 {
		slices.SortFunc(mounts, func(a, b string) int { return len(b) - len(a) })
		if err := u.change(ctx, "umount "+quoteAll(mounts), ""); err != nil {
			return err
		}
	}
	return u.change(ctx, "rm -rf "+quoteAll(paths), "")
}

// purge purges packages setup installed. apt would also remove whatever depends on them, so it's asked first, and
// nothing that setup didn't install goes. dpkg would remove the directories in kept too, once empty, though they were
// on the node before the packages, so a file in each keeps them while it purges.
func (u *undoer) purge(ctx context.Context, names, kept []string) error {
	out, ok, err := u.read(ctx, "apt-get -s -q purge "+strings.Join(names, " "))
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("apt can't purge %s: %s", prose.JoinAnd(names), remote.LastLine(out))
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
		return fmt.Errorf("purging %s would also remove %s, which setup didn't install; remove what needs them first, or keep them", prose.JoinAnd(names), prose.JoinAnd(others))
	}
	var markers []string
	for _, dir := range slices.Compact(slices.Sorted(slices.Values(kept))) {
		markers = append(markers, dir+"/.velrod-keep")
	}
	if len(markers) == 0 {
		return u.change(ctx, apt.Get+" purge "+strings.Join(names, " "), "")
	}
	if err := u.change(ctx, "for f in "+quoteAll(markers)+`; do if [ -d "${f%/*}" ]; then touch "$f"; fi; done`, ""); err != nil {
		return err
	}
	purged := u.change(ctx, apt.Get+" purge "+strings.Join(names, " "), "")
	return cmp.Or(purged, u.change(context.WithoutCancel(ctx), "rm -f "+quoteAll(markers), ""))
}

// baseName is a package's name without its architecture, which dpkg and apt add to some
func baseName(name string) string {
	base, _, _ := strings.Cut(name, ":")
	return base
}

// Undone says what undoing the change did, in a sentence.
func (c Change) Undone() string {
	switch c.Kind {
	case ChangeFile:
		if c.Backup != "" {
			return fmt.Sprintf("Put back the earlier %s, kept as %s.", c.Path, c.Backup)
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
	case ChangeDirectory:
		return fmt.Sprintf("Removed the directory %s.", c.Path)
	case ChangeRuntimeData:
		return fmt.Sprintf("Removed %s's data: %s.", c.Name, prose.JoinAnd(c.Files))
	case ChangeControlPlane:
		return "Reset the control plane with kubeadm reset, then removed what that leaves: iptables rules, images, network links and routing rules, " +
			"CNI files, mounts and directories, and put back the kernel settings the cluster changed."
	case ChangePodNetwork:
		return fmt.Sprintf("Deleted %s from the cluster; resetting the control plane removes what it left on the node.", c.Name)
	case ChangeJoin:
		return "Reset the node with kubeadm reset, then removed what that leaves: iptables rules, images, network links and routing rules, " +
			"CNI files, mounts and directories, and put back the kernel settings the cluster changed."
	case ChangeBackup:
		return fmt.Sprintf("Removed the upgrade's backup, %s.", c.Path)
	case ChangeUpgrade:
		return fmt.Sprintf("Left what %s changed to kubeadm reset, which undoing the node's setup runs.", c.Name)
	case ChangeAddOn:
		return fmt.Sprintf("Left %s to kubeadm reset, which deletes it with the rest of the cluster's data.", c.Name)
	case ChangeObserver:
		return fmt.Sprintf("Left %s to kubeadm reset, which deletes it with the rest of the cluster's data.", c.Name)
	case ChangeKubeconfig:
		if c.Backup != "" {
			return fmt.Sprintf("Put back the kubeconfig %s had at %s.", c.Name, c.Path)
		}
		return fmt.Sprintf("Removed %s's copy of the cluster's admin kubeconfig, %s.", c.Name, c.Path)
	}
	return string(c.Kind)
}
