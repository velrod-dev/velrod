package setup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/precheck"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/rollback"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
	"github.com/velrod-dev/velrod/apps/server/internal/volumes"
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
// own, a *volumes.HeldError when a node that leaves a cluster that stays up holds volumes, and scope.ErrChecking,
// ErrSettingUp or ErrRollingBack while a run it sees waits or runs.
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
	if err := volumes.Leave(ctx, tx, sc); err != nil {
		return rollback.Rollback{}, err
	}
	if err := LeaveGateway(ctx, tx, sc); err != nil {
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
		// The cluster went with its setup, and its gateway and certificates with it, or the node has left, and is no way in any more
		if _, err := tx.Exec(ctx, `WITH g AS (DELETE FROM gateways WHERE cluster_id = $1 AND $2::uuid IS NULL),
			c AS (DELETE FROM cluster_certificates WHERE cluster_id = $1 AND $2::uuid IS NULL)
			DELETE FROM gateway_nodes WHERE node_id = $2`, sc.Args()...); err != nil {
			return err
		}
		if sc.Node == nil {
			if err := volumes.WentWithCluster(ctx, tx, sc.Cluster); err != nil {
				return err
			}
		}
	}
	if err := rollback.Finish(ctx, tx, job.Args.RollbackID, failure); err != nil {
		return err
	}
	if _, err := river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, job); err != nil {
		return err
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
	access
}

// NewRollbackWorker returns a RollbackWorker that records rollbacks in store.
func NewRollbackWorker(store *Store, clusters ClusterGetter, keys SignerSource) *RollbackWorker {
	return &RollbackWorker{access: newAccess(store, clusters, keys)}
}

// Timeout leaves a minute beyond the nodes' own limit, which they share since they run in parallel, and a node leaving a
// cluster that stays up, rolled back on its own or as one Velrod connected is, takes as long again to drain first. Public
// traffic goes out of a connected cluster before that.
func (w *RollbackWorker) Timeout(*river.Job[RollbackArgs]) time.Duration {
	return removalTimeout + drainTimeout + nodeTimeout + time.Minute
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
	undo, err := w.store.toUndo(ctx, c.ID)
	if err != nil {
		return w.retryOrFail(ctx, job, err)
	}

	// The folders of volumes go with the cluster, but for a connected one's, which stays up
	var held map[uuid.UUID][]volumes.Volume
	if !c.Connected {
		if held, err = volumes.OnNodes(ctx, w.store.pool, c.ID); err != nil {
			return w.retryOrFail(ctx, job, err)
		}
	}

	// What a node has left: changes to undo, volumes, or in a connected cluster, which stays up, leaving it, which a worker
	// whose changes are all undone may not have finished, as when deleting its Node failed. The nodes a connected
	// cluster came with never leave it, whatever upgrades changed on them.
	pending := func(n nodes.Node) bool {
		if c.Connected {
			_, reached := undo[n.ID]
			return reached && !n.Connected
		}
		return len(undo[n.ID]) > 0 || len(held[n.ID]) > 0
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
	rollBack := func(n nodes.Node) (bool, error) {
		return w.rollBackNode(ctx, n, signer, known[n.ID], undo[n.ID], held[n.ID], log)
	}
	if c.Connected {
		// A connected cluster stays up: what Velrod put in it for public traffic goes first, then each node leaves it as
		// kubeadm removes one, through its control plane, listed first
		failure, err := w.closeGateway(ctx, c, signer, known, log)
		if err := firstErr(ctx.Err(), err); err != nil {
			return w.retryOrFail(ctx, job, err)
		}
		if failure != "" {
			log(uuid.Nil, runlog.Error, failure)
			if err := w.store.finishRollback(ctx, job, r, failure); err != nil {
				return w.retryOrFail(ctx, job, err)
			}
			return nil
		}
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
// fails, then deletes the folders of the volumes it held. It reports whether it all was, and an error only when it couldn't
// record it.
func (w *RollbackWorker) rollBackNode(ctx context.Context, n nodes.Node, signer ssh.Signer, known ssh.PublicKey, changes []recorded, held []volumes.Volume,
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
	if len(held) > 0 {
		if ok, err := w.wipeVolumes(ctx, conn, n, held, nodeLog); !ok {
			return false, err
		}
	}
	nodeLog(runlog.Success, "Rolled back: the node is as it was before setup.")
	return true, nil
}

// wipeVolumes deletes the volumes the node holds, once nothing of its cluster runs there. It reports whether it did, and an
// error only when it couldn't record it.
func (w *RollbackWorker) wipeVolumes(ctx context.Context, conn *node, n nodes.Node, held []volumes.Volume, log func(runlog.Level, string)) (bool, error) {
	names := make([]string, len(held))
	for i, v := range held {
		names[i] = v.Name
	}
	log(runlog.Info, fmt.Sprintf("Deleting the %s kept here, with everything in %s: %s.",
		prose.Agree(len(held), "volume", "volumes"), prose.Agree(len(held), "it", "them"), prose.JoinAnd(names)))
	if err := conn.change(ctx, volumes.Wipe, ""); err != nil {
		log(runlog.Error, prose.Sentence(err))
		return false, nil
	}
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	err := volumes.WentWithNode(record, w.store.pool, n.ID)
	return err == nil, err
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
