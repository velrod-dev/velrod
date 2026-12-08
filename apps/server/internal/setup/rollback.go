package setup

import (
	"cmp"
	"context"
	"encoding/json"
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

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/precheck"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/rollback"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

// ErrRollingBack means the cluster is being rolled back.
var ErrRollingBack = errors.New("the cluster is being rolled back")

// StartRollback queues a rollback of the cluster's setup. It returns ErrNoRun when there's no setup to roll back,
// ErrRunning while a setup waits or runs, ErrChecking while a check does, ErrRollingBack while a rollback does, and
// ErrClusterNotFound for an unknown cluster.
func (s *Store) StartRollback(ctx context.Context, clusterID uuid.UUID) (rollback.Rollback, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return rollback.Rollback{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Locks the cluster, as starting a check or a setup does, so none of them can start together
	if _, err := tx.Exec(ctx, `SELECT 1 FROM clusters WHERE id = $1 FOR UPDATE`, clusterID); err != nil {
		return rollback.Rollback{}, err
	}
	// In a statement of its own, which sees what committed while the lock waited
	var setUp, settingUp, checking bool
	err = tx.QueryRow(ctx, `SELECT
			EXISTS (SELECT 1 FROM setup_runs WHERE cluster_id = c.id),
			EXISTS (SELECT 1 FROM setup_runs WHERE cluster_id = c.id AND status IN ('queued', 'running')),
			EXISTS (SELECT 1 FROM precheck_runs WHERE cluster_id = c.id AND status IN ('queued', 'running'))
		FROM clusters c WHERE c.id = $1`, clusterID).Scan(&setUp, &settingUp, &checking)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return rollback.Rollback{}, ErrClusterNotFound
	case err != nil:
		return rollback.Rollback{}, err
	case settingUp:
		return rollback.Rollback{}, ErrRunning
	case checking:
		return rollback.Rollback{}, ErrChecking
	case !setUp:
		return rollback.Rollback{}, ErrNoRun
	}
	r, err := rollback.Insert(ctx, tx, clusterID, nil, rollback.StepSetup, false, false)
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

// StartNodeRollback queues a rollback of a node's own setup, as it joined a cluster that's set up: Velrod drains it
// from the control plane, undoes what its setup changed on it, kubeadm join first, then deletes its Node, as kubeadm's
// docs remove a node. Other nodes' rollbacks go side by side. It returns ErrNodeNotFound for an unknown node, ErrNoRun
// when the node has no setup of its own, and ErrRunning, ErrChecking or ErrRollingBack while the node, or its whole
// cluster, is being set up, checked or rolled back.
func (s *Store) StartNodeRollback(ctx context.Context, nodeID uuid.UUID) (rollback.Rollback, error) {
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
	var exists, setUp, settingUp, checking bool
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM nodes WHERE id = $2 AND cluster_id = c.id),
			EXISTS (SELECT 1 FROM setup_runs WHERE node_id = $2),
			EXISTS (SELECT 1 FROM setup_runs WHERE cluster_id = c.id AND (node_id IS NULL OR node_id = $2) AND status IN ('queued', 'running')),
			EXISTS (SELECT 1 FROM precheck_runs WHERE cluster_id = c.id AND (node_id IS NULL OR node_id = $2) AND status IN ('queued', 'running'))
		FROM clusters c WHERE c.id = $1`, clusterID, nodeID).Scan(&exists, &setUp, &settingUp, &checking)
	switch {
	case errors.Is(err, pgx.ErrNoRows), err == nil && !exists:
		// Deleted, with its cluster or on its own, while the lock waited
		return rollback.Rollback{}, ErrNodeNotFound
	case err != nil:
		return rollback.Rollback{}, err
	case settingUp:
		return rollback.Rollback{}, ErrRunning
	case checking:
		return rollback.Rollback{}, ErrChecking
	case !setUp:
		return rollback.Rollback{}, ErrNoRun
	}
	r, err := rollback.Insert(ctx, tx, clusterID, &nodeID, rollback.StepSetup, false, false)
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

// recorded is a change a setup stage made on a node, and where it's recorded.
type recorded struct {
	runID  uuid.UUID
	stage  string
	change Change
}

// toUndo returns each node's changes from every setup of the cluster, its nodes' own included, newest first: the
// latest setup's last change first. Each one undone is dropped from the record as it goes, so a retry undoes only
// what's left.
func (s *Store) toUndo(ctx context.Context, clusterID uuid.UUID) (map[uuid.UUID][]recorded, error) {
	return s.undoWhere(ctx, `r.cluster_id = $1`, clusterID)
}

// toUndoNode returns the node's changes from every setup it went through, its own or, for a node set up with its
// cluster, the cluster's, newest first, as toUndo does for the cluster.
func (s *Store) toUndoNode(ctx context.Context, nodeID uuid.UUID) ([]recorded, error) {
	undo, err := s.undoWhere(ctx, `st.node_id = $1`, nodeID)
	return undo[nodeID], err
}

func (s *Store) undoWhere(ctx context.Context, where string, id uuid.UUID) (map[uuid.UUID][]recorded, error) {
	rows, _ := s.pool.Query(ctx, `SELECT st.run_id, st.node_id, st.stage, st.changes FROM setup_stages st
		JOIN setup_runs r ON r.id = st.run_id WHERE `+where+` ORDER BY r.created_at DESC, r.id DESC, st.position DESC`, id)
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

// finishRollback marks the rollback done, removing the setups it rolled back, the cluster's, or a node's own and its
// stages in the cluster's, or failed with failure, and completes its job, in one transaction. A node's, on the way to
// removing it, queues the rollback of its checks next, which removes it, or removes it now when it has no checks. A rollback done on the way to deleting the cluster queues the rollback of its checks next,
// undoing their fixes, which deletes it once it's done; or deletes it now, when it has no checks.
func (s *Store) finishRollback(ctx context.Context, job *river.Job[RollbackArgs], r rollback.Rollback, failure string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if failure == "" && r.NodeID == nil {
		if _, err := tx.Exec(ctx, `DELETE FROM setup_runs WHERE cluster_id = $1`, r.ClusterID); err != nil {
			return err
		}
	}
	if failure == "" && r.NodeID != nil {
		if _, err := tx.Exec(ctx, `DELETE FROM setup_stages WHERE node_id = $1`, *r.NodeID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM setup_runs WHERE node_id = $1`, *r.NodeID); err != nil {
			return err
		}
	}
	if err := rollback.Finish(ctx, tx, job.Args.RollbackID, failure); err != nil {
		return err
	}
	if _, err := river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, job); err != nil {
		return err
	}
	if failure == "" && r.ThenDelete && r.NodeID != nil {
		return s.removeNodeNext(ctx, tx, r)
	}
	if failure == "" && r.ThenDelete && r.NodeID == nil {
		var checked bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM precheck_runs WHERE cluster_id = $1)`, r.ClusterID).Scan(&checked); err != nil {
			return err
		}
		if !checked {
			if _, err := tx.Exec(ctx, `DELETE FROM clusters WHERE id = $1`, r.ClusterID); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}
		next, err := rollback.Insert(ctx, tx, r.ClusterID, nil, rollback.StepChecks, true, true)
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
	}
	return tx.Commit(ctx)
}

// removeNodeNext queues the rollback of a node's checks, which removes the node once it's done, or removes it now when
// no checks could have fixed it, and commits tx.
func (s *Store) removeNodeNext(ctx context.Context, tx pgx.Tx, r rollback.Rollback) error {
	var checked bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM precheck_runs WHERE cluster_id = $1 AND (node_id IS NULL OR node_id = $2))`,
		r.ClusterID, *r.NodeID).Scan(&checked); err != nil {
		return err
	}
	if !checked {
		if _, err := tx.Exec(ctx, `DELETE FROM nodes WHERE id = $1`, *r.NodeID); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	next, err := rollback.Insert(ctx, tx, r.ClusterID, r.NodeID, rollback.StepChecks, true, true)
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

// Timeout leaves a minute beyond the nodes' own limit, which they share since they run in parallel, and a node rolled
// back on its own takes as long again to drain first.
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
	// A bug on one node fails the job, rather than crash the worker
	var wg jobs.Group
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
	bug := wg.Wait()
	if err := firstErr(ctx.Err(), storeErr, bug); err != nil {
		return w.retryOrFail(ctx, job, err)
	}

	failure := ""
	if len(failed) > 0 {
		failure = fmt.Sprintf("Rollback failed on %s.", joinAnd(inOrder(c, failed)))
		log(uuid.Nil, runlog.Error, failure)
		if r.ThenDelete {
			log(uuid.Nil, runlog.Info, "The cluster stays. Deleting it again carries on from where this stopped.")
		}
	} else {
		log(uuid.Nil, runlog.Success, "Finished: every node is as it was before setup, and the setup is removed.")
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

// workNode rolls back a node's own setup, as kubeadm's docs remove a node (kubernetes.io/docs/setup/production-environment/
// tools/kubeadm/create-cluster-kubeadm, "Remove the node", checked 2026-12-08): it drains the node from the control
// plane, undoes what setup changed on it, kubeadm reset first, then deletes its Node. Each step that's done already,
// as on a retry, finds nothing to do.
func (w *RollbackWorker) workNode(ctx context.Context, job *river.Job[RollbackArgs], r rollback.Rollback, c clusters.Cluster, signer ssh.Signer,
	known map[uuid.UUID]ssh.PublicKey, log runlog.Logger) error {
	i := slices.IndexFunc(c.Nodes, func(n nodes.Node) bool { return n.ID == *r.NodeID })
	cp := slices.IndexFunc(c.Nodes, func(n nodes.Node) bool { return n.Role == nodes.RoleControlPlane })
	if i == -1 || cp == -1 {
		// Deleted since it began, which takes the rollback with it
		return nil
	}
	n, controlPlane := c.Nodes[i], c.Nodes[cp]
	undo, err := w.store.toUndoNode(ctx, n.ID)
	if err != nil {
		return w.retryOrFail(ctx, job, err)
	}
	log(uuid.Nil, runlog.Info, fmt.Sprintf("Rolling %s's setup back: draining it, undoing what setup changed on it, then deleting its Node from %s.", n.Name, c.Name))
	failure, err := w.removeNode(ctx, c, controlPlane, n, signer, known, undo, log)
	if err := firstErr(ctx.Err(), err); err != nil {
		return w.retryOrFail(ctx, job, err)
	}
	if failure != "" {
		log(uuid.Nil, runlog.Error, failure)
		if r.ThenDelete {
			log(uuid.Nil, runlog.Info, fmt.Sprintf("%s stays. Removing it again carries on from where this stopped.", n.Name))
		}
	} else {
		log(uuid.Nil, runlog.Success, fmt.Sprintf("Finished: %s is as it was before setup, and no longer in %s.", n.Name, c.Name))
		if r.ThenDelete {
			log(uuid.Nil, runlog.Info, fmt.Sprintf("Removing %s next: first its checks roll back, undoing the fixes they ran.", n.Name))
		}
	}
	if err := w.store.finishRollback(ctx, job, r, failure); err != nil {
		return w.retryOrFail(ctx, job, err)
	}
	slog.Info("rolled setup back", "cluster", c.Name, "node", n.Name, "rollback", job.Args.RollbackID, "failed", failure != "")
	return nil
}

// removeNode drains n through the control plane, undoes its changes, and deletes its Node. It returns why it failed,
// if it did, and an error only when it couldn't record how it went.
func (w *RollbackWorker) removeNode(ctx context.Context, c clusters.Cluster, controlPlane, n nodes.Node, signer ssh.Signer,
	known map[uuid.UUID]ssh.PublicKey, undo []recorded, log runlog.Logger) (string, error) {
	cpLog := func(level runlog.Level, message string) { log(controlPlane.ID, level, message) }
	target := remote.Target{Address: controlPlane.Address, Port: controlPlane.SSHPort, User: controlPlane.SSHUser}
	cpLog(runlog.Info, fmt.Sprintf("Connecting to %s, the control plane, on port %d as %s.", target.Address, target.Port, target.User))
	conn, err := connect(ctx, w.dial, target, signer, known[controlPlane.ID], cpLog)
	if err != nil {
		cpLog(runlog.Error, sentence(err))
		return fmt.Sprintf("Velrod couldn't log in to %s, the control plane, to drain %s and delete its Node.", controlPlane.Name, n.Name), nil
	}
	defer conn.close()

	// A Node with the node's name may be another server's, one that took the name while this one never joined or
	// after it left: only the one this server runs is drained and deleted
	k8s, found, failure, err := readNode(ctx, conn, c, controlPlane, n, cpLog)
	if failure != "" || err != nil {
		return failure, err
	}
	ours := false
	if !found {
		cpLog(runlog.Info, fmt.Sprintf("%s isn't in the cluster, so there's nothing to drain.", n.Name))
	} else {
		want, recorded := joinedAs(undo)
		if !recorded {
			// Joined before Velrod kept a record, or an earlier try undid the join with its record: the server says
			want, err = w.serverIdentity(ctx, n, signer, known[n.ID], log)
			if err != nil {
				return fmt.Sprintf("Velrod couldn't tell whether the Node named %s in %s runs on %s, so it stopped before changing anything. %s", n.Name, c.Name, n.Name, sentence(err)), nil
			}
		}
		ours = want.same(k8s)
		if !ours {
			cpLog(runlog.Warning, fmt.Sprintf("The Node named %s runs on another server, by the machine ID and system UUID it reports. Velrod leaves it, and undoes setup on %s alone.", n.Name, n.Name))
		} else {
			cpLog(runlog.Info, fmt.Sprintf("Draining %s: no new Pods go to it, and its Pods move to other nodes, all but those DaemonSets run there.", n.Name))
			drain := fmt.Sprintf("%s drain %s --ignore-daemonsets --delete-emptydir-data --force --timeout=%s", kubectl, shellQuote(n.Name), drainTimeout)
			if err := conn.change(ctx, drain, ""); err != nil {
				cpLog(runlog.Error, sentence(err))
				return fmt.Sprintf("Velrod couldn't drain %s, so it's left as it is, set up. The log says which Pods wouldn't leave; once they can, roll back again.", n.Name), nil
			}
		}
	}

	if len(undo) == 0 {
		log(n.ID, runlog.Info, "Setup changed nothing on the node, so there's nothing to undo.")
	} else {
		ok, err := w.rollBackNode(ctx, n, signer, known[n.ID], undo, log)
		if err != nil {
			return "", err
		}
		if !ok {
			if ours {
				return fmt.Sprintf("Rollback failed on %s. Its Node stays in %s, cordoned, so no new Pods go to it.", n.Name, c.Name), nil
			}
			return fmt.Sprintf("Rollback failed on %s.", n.Name), nil
		}
	}
	if !ours {
		return "", nil
	}

	// Another server could have taken the name while this one was reset, so the Node is read again before it goes
	again, found, failure, err := readNode(ctx, conn, c, controlPlane, n, cpLog)
	if failure != "" || err != nil {
		return failure, err
	}
	if found && !again.same(k8s) {
		cpLog(runlog.Warning, fmt.Sprintf("Another server took the name %s while Velrod reset this one, so its Node stays.", n.Name))
		return "", nil
	}
	if found {
		cpLog(runlog.Info, fmt.Sprintf("Deleting %s's Node from the cluster.", n.Name))
		if err := conn.change(ctx, kubectl+" delete node "+shellQuote(n.Name)+" --ignore-not-found", ""); err != nil {
			cpLog(runlog.Error, sentence(err))
			return fmt.Sprintf("%s is as it was before setup, but Velrod couldn't delete its Node from %s. Roll back again to delete it.", n.Name, c.Name), nil
		}
	}
	return "", nil
}

// readNode reads the Node with n's name from the control plane, and which server runs it. It returns why it failed, if
// the API server didn't answer, and an error only when it couldn't record how it went.
func readNode(ctx context.Context, conn *node, c clusters.Cluster, controlPlane, n nodes.Node, cpLog func(runlog.Level, string)) (identity, bool, string, error) {
	out, ok, err := conn.read(ctx, kubectl+" get node "+shellQuote(n.Name)+" -o json --ignore-not-found 2>&1")
	if err != nil {
		return identity{}, false, "", err
	}
	if !ok {
		cpLog(runlog.Error, "kubectl couldn't read the cluster's nodes: "+lastLine(out))
		return identity{}, false, fmt.Sprintf("Velrod couldn't tell whether %s is in %s: the API server didn't answer on %s.", n.Name, c.Name, controlPlane.Name), nil
	}
	if strings.TrimSpace(out) == "" {
		return identity{}, false, "", nil
	}
	var k kubeNode
	if err := json.Unmarshal([]byte(out), &k); err != nil {
		cpLog(runlog.Error, fmt.Sprintf("kubectl's answer for %s's Node didn't read as a Node: %v.", n.Name, err))
		return identity{}, false, fmt.Sprintf("Velrod couldn't tell whether %s is in %s.", n.Name, c.Name), nil
	}
	return k.identity(), true, "", nil
}

// joinedAs is the server a join recorded behind the node's Node, if one of its changes did.
func joinedAs(undo []recorded) (identity, bool) {
	for _, r := range undo {
		if r.change.Kind == ChangeJoin && r.change.MachineID != "" {
			return identity{r.change.MachineID, r.change.SystemUUID}, true
		}
	}
	return identity{}, false
}

// serverIdentity logs in to the node and reads its machine ID and system UUID, as its kubelet would report them.
func (w *RollbackWorker) serverIdentity(ctx context.Context, n nodes.Node, signer ssh.Signer, known ssh.PublicKey, log runlog.Logger) (identity, error) {
	nodeLog := func(level runlog.Level, message string) { log(n.ID, level, message) }
	target := remote.Target{Address: n.Address, Port: n.SSHPort, User: n.SSHUser}
	nodeLog(runlog.Info, fmt.Sprintf("Connecting to %s on port %d as %s, to tell its Node from another server's.", target.Address, target.Port, target.User))
	conn, err := connect(ctx, w.dial, target, signer, known, nodeLog)
	if err != nil {
		return identity{}, fmt.Errorf("couldn't log in to %s: %w", n.Name, err)
	}
	defer conn.close()
	// A server without firmware tables has no system UUID
	out, ok, err := conn.read(ctx, "cat /etc/machine-id && { cat /sys/class/dmi/id/product_uuid 2>/dev/null || true; }")
	if err != nil {
		return identity{}, err
	}
	lines := strings.Fields(out)
	if !ok || len(lines) == 0 {
		return identity{}, fmt.Errorf("couldn't read %s's machine ID", n.Name)
	}
	id := identity{machineID: lines[0]}
	if len(lines) > 1 {
		id.systemUUID = lines[1]
	}
	return id, nil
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
		var kept []string
		for _, r := range batch {
			kept = append(kept, r.change.Files...)
		}
		return u.purge(ctx, names, kept)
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
		out, exists, err := u.read(ctx, "find "+shellQuote(c.Path)+" -mindepth 1 -maxdepth 1 -print -quit")
		if err != nil || !exists {
			return err
		}
		if left := strings.TrimSpace(out); left != "" {
			return fmt.Errorf("%s isn't empty: setup made it, and %s has been put in it since; move that out, then roll back again", c.Path, left)
		}
		return u.change(ctx, "rmdir "+shellQuote(c.Path), "")
	case ChangeKubeconfig:
		if err := u.removeOrPutBack(ctx, c.Path, c.Backup); err != nil {
			return err
		}
		// kubectl caches what it learns of the cluster there; anything else is someone else's, and keeps the directory
		for _, dir := range c.Files {
			cmd := "rm -rf " + shellQuote(dir+"/cache") + " && if [ -d " + shellQuote(dir) + " ]; then rmdir --ignore-fail-on-non-empty " + shellQuote(dir) + "; fi"
			if err := u.change(ctx, cmd, ""); err != nil {
				return err
			}
		}
		return nil
	case ChangeRuntimeData:
		return u.removeRuntimeData(ctx, c)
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
	if err := u.change(ctx, "kubeadm reset --force --cri-socket "+c.Path+" --cleanup-tmp-dir", ""); err != nil {
		return err
	}
	// Their chains are named KUBE-, FLANNEL-, CNI- and CILIUM_, as are the rules that lead to them; the rest stay
	if err := u.change(ctx, `for t in iptables ip6tables; do if command -v "$t-save" >/dev/null; then "$t-save" | grep -v -e KUBE- -e FLANNEL- -e CNI- -e CILIUM_ | "$t-restore"; fi; done`, ""); err != nil {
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
			if err := u.change(ctx, "mv -f "+shellQuote(f)+" "+shellQuote(kept), ""); err != nil {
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
		return u.change(ctx, "rm -f "+shellQuote(path), "")
	}
	if _, kept, err := u.read(ctx, "test -e "+shellQuote(backup)); err != nil {
		return err
	} else if !kept {
		return fmt.Errorf("the copy of %s setup kept, %s, is gone, so it can't be put back", path, backup)
	}
	return u.change(ctx, "mv -f "+shellQuote(backup)+" "+shellQuote(path), "")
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
	var markers []string
	for _, dir := range slices.Compact(slices.Sorted(slices.Values(kept))) {
		markers = append(markers, dir+"/.velrod-keep")
	}
	if len(markers) == 0 {
		return u.change(ctx, aptGet+" purge "+strings.Join(names, " "), "")
	}
	if err := u.change(ctx, "for f in "+quoteAll(markers)+`; do if [ -d "${f%/*}" ]; then touch "$f"; fi; done`, ""); err != nil {
		return err
	}
	purged := u.change(ctx, aptGet+" purge "+strings.Join(names, " "), "")
	return cmp.Or(purged, u.change(context.WithoutCancel(ctx), "rm -f "+quoteAll(markers), ""))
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
	case ChangeDirectory:
		return fmt.Sprintf("Removed the directory %s.", c.Path)
	case ChangeRuntimeData:
		return fmt.Sprintf("Removed %s's data: %s.", c.Name, joinAnd(c.Files))
	case ChangeControlPlane:
		return "Reset the control plane with kubeadm reset, then removed what that leaves: iptables rules, images, network links and routing rules, " +
			"CNI files, mounts and directories, and put back the kernel settings the cluster changed."
	case ChangePodNetwork:
		return fmt.Sprintf("Deleted %s from the cluster; resetting the control plane removes what it left on the node.", c.Name)
	case ChangeJoin:
		return "Reset the node with kubeadm reset, then removed what that leaves: iptables rules, images, network links and routing rules, " +
			"CNI files, mounts and directories, and put back the kernel settings the cluster changed."
	case ChangeKubeconfig:
		if c.Backup != "" {
			return fmt.Sprintf("Put back the kubeconfig %s had at %s.", c.Name, c.Path)
		}
		return fmt.Sprintf("Removed %s's copy of the cluster's admin kubeconfig, %s.", c.Name, c.Path)
	}
	return string(c.Kind)
}
