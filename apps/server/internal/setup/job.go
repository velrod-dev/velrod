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
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

// stageTimeout bounds each stage on a node, and nodeTimeout everything a rollback undoes on one. A stage's downloads
// give up on their own once they stall, so its limit leaves room for a slow link
const (
	stageTimeout = 30 * time.Minute
	nodeTimeout  = 10 * time.Minute
)

// Args is the job that works one run.
type Args struct {
	RunID uuid.UUID `json:"runId"`
}

func (Args) Kind() string { return "setup" }

// InsertOpts gives a run two more tries after a database error. A retry picks up where the last left off: a stage
// that finished stays done, and the stages run again are the ones left, each safe to run again.
func (Args) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 3} }

// ClusterGetter reads a cluster with its nodes.
type ClusterGetter interface {
	Get(ctx context.Context, id uuid.UUID) (clusters.Cluster, error)
}

// SignerSource gives Velrod's SSH key for logging in to nodes.
type SignerSource interface {
	Signer(ctx context.Context) (ssh.Signer, error)
}

// Worker works runs: it takes each node through the stages it has left, and records how each went.
type Worker struct {
	river.WorkerDefaults[Args]
	store    *Store
	clusters ClusterGetter
	keys     SignerSource
	dial     dialFunc
	// stage runs one stage on a node; a test replaces it
	stage stageFunc
}

// stageFunc runs one stage on a node, and returns what it changed there, including on failure.
type stageFunc func(ctx context.Context, r stageRun, stage string) ([]Change, error)

// stageRun is what a stage runs with: the login to its node, the cluster and the node, the run, and the cluster's
// control plane, which the workers wait for and join through.
type stageRun struct {
	conn         *node
	cluster      clusters.Cluster
	node         nodes.Node
	runID        uuid.UUID
	controlPlane *controlPlane
	// joining is a node's own run, as it joins a cluster that's set up: it gets the Kubernetes the API server runs
	joining bool
}

// NewWorker returns a Worker that records runs in store.
func NewWorker(store *Store, clusters ClusterGetter, keys SignerSource) *Worker {
	return &Worker{store: store, clusters: clusters, keys: keys, dial: dialSSH, stage: runStage}
}

func runStage(ctx context.Context, r stageRun, stage string) ([]Change, error) {
	switch stage {
	case StagePackages:
		// The cluster's version, or for a node joining a cluster that's set up, the release its API server runs
		kubernetes := r.cluster.KubernetesVersion
		if r.joining {
			var err error
			if kubernetes, err = r.controlPlane.serverVersion(ctx); err != nil {
				return nil, err
			}
			r.conn.log(runlog.Info, fmt.Sprintf("The API server runs Kubernetes %s, so the node gets exactly that: the kubelet must not be newer than the API server.", kubernetes))
		}
		return installPackages(ctx, r.conn, r.cluster, r.runID, kubernetes)
	case StageControlPlane:
		return createControlPlane(ctx, r.conn, r.cluster, r.node, r.runID)
	case StagePodNetwork:
		return installPodNetwork(ctx, r.conn, r.cluster, r.node, r.runID)
	case StageJoin:
		return joinCluster(ctx, r)
	}
	return nil, fmt.Errorf("unknown stage %q", stage)
}

// Timeout leaves a minute beyond the longest the nodes take, in parallel: the control plane's stages, then a worker's
// joining once they're done, and rebalancing CoreDNS after.
func (w *Worker) Timeout(*river.Job[Args]) time.Duration {
	return time.Duration(len(stages[nodes.RoleControlPlane])+1)*stageTimeout + spreadTimeout + time.Minute
}

// Work takes the run's nodes through their stages and records how it went. A bug in it fails the run as an error would, rather than leave it unfinished.
func (w *Worker) Work(ctx context.Context, job *river.Job[Args]) (err error) {
	j := runJob[Args]{store: w.store, job: job, runID: job.Args.RunID, noun: "setup"}
	var bug error
	defer func() {
		if bug != nil {
			err = j.retryOrFail(ctx, bug)
		}
	}()
	defer jobs.Recover(&bug)
	return w.work(ctx, j)
}

func (w *Worker) work(ctx context.Context, j runJob[Args]) error {
	job := j.job
	clusterID, nodeID, err := w.store.begin(ctx, job.Args.RunID)
	if errors.Is(err, errRunGone) {
		return nil
	}
	if err != nil {
		return j.retryOrFail(ctx, err)
	}
	c, err := w.clusters.Get(ctx, clusterID)
	if errors.Is(err, clusters.ErrNotFound) {
		return nil
	}
	if err != nil {
		return j.retryOrFail(ctx, err)
	}
	log := w.store.logger(ctx, job.Args.RunID)
	if job.Attempt > 1 {
		log(uuid.Nil, runlog.Info, fmt.Sprintf("Trying again, from where it stopped: attempt %d of %d.", job.Attempt, job.MaxAttempts))
	}
	signer, err := w.keys.Signer(ctx)
	if err != nil {
		// Trying again won't help: the key is missing, or the encryption key doesn't open it
		message := fmt.Sprintf("Velrod couldn't read its SSH key: %v.", err)
		log(uuid.Nil, runlog.Error, message)
		return j.giveUp(ctx, message)
	}
	known, err := nodes.HostKeys(ctx, w.store.pool, c.ID)
	if err != nil {
		return j.retryOrFail(ctx, err)
	}
	left, err := w.store.remaining(ctx, job.Args.RunID)
	if err != nil {
		return j.retryOrFail(ctx, err)
	}

	var names []string
	for _, n := range c.Nodes {
		if len(left[n.ID]) > 0 {
			names = append(names, n.Name)
		}
	}
	log(uuid.Nil, runlog.Info, fmt.Sprintf("Setting up %s.", prose.JoinAnd(names)))
	// The cluster has one control plane, listed first; set up on an earlier try, it's ready for the workers already
	first := c.Nodes[0]
	cp := newControlPlane(first, func(ctx context.Context) (*node, error) {
		return connect(ctx, w.dial, remote.Target{Address: first.Address, Port: first.SSHPort, User: first.SSHUser}, signer, known[first.ID],
			func(level runlog.Level, message string) { log(first.ID, level, message) })
	})
	if len(left[first.ID]) == 0 {
		cp.done(true)
	}
	run := stagedRun{store: w.store, dial: w.dial, stage: w.stage, wait: waitToJoin}
	var mu sync.Mutex
	var failed, joined []string
	var storeErr error
	// A bug on one node fails the job, rather than crash the worker
	var wg jobs.Group
	for _, n := range c.Nodes {
		if len(left[n.ID]) == 0 {
			continue
		}
		wg.Go(func() {
			var ok bool
			var err error
			if n.ID == first.ID {
				// Even when it hits a bug, so the workers waiting for it go on
				defer func() { cp.done(ok && err == nil) }()
			}
			var end nodeEnd
			end, err = run.runNode(ctx, stageRun{cluster: c, node: n, runID: job.Args.RunID, controlPlane: cp, joining: nodeID != nil},
				signer, known[n.ID], left[n.ID], log)
			ok = end == nodeDone
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				storeErr = err
			} else if !ok {
				failed = append(failed, n.Name)
			} else if slices.Contains(left[n.ID], StageJoin) {
				joined = append(joined, n.Name)
			}
		})
	}
	bug := wg.Wait()
	// The workers' join token goes, and CoreDNS rebalances across every node that joined, on this try or an earlier one
	inCluster := 1 + len(joined)
	for _, n := range c.Nodes[1:] {
		if len(left[n.ID]) == 0 {
			inCluster++
		}
	}
	if nodeID != nil {
		// A node joining on its own counts the nodes the API server has, which other nodes' runs may be adding to
		inCluster = 0
		if len(joined) > 0 {
			if inCluster, err = cp.nodeCount(ctx); err != nil {
				log(first.ID, runlog.Warning, "Velrod couldn't count the cluster's nodes, so CoreDNS keeps running where it is: "+prose.Sentence(err))
			}
		}
	}
	cp.finish(ctx, inCluster)
	// Stopped part way, by a shutdown, the database or a bug on a node: try again from where it stopped
	if err := firstErr(ctx.Err(), storeErr, bug); err != nil {
		return j.retryOrFail(ctx, err)
	}

	failure := ""
	if len(failed) > 0 {
		// Nodes keep the order the cluster lists them in, whichever failed first
		failure = fmt.Sprintf("Setup failed on %s.", prose.JoinAnd(inOrder(c, failed)))
		log(uuid.Nil, runlog.Error, failure)
	} else if nodeID != nil {
		log(uuid.Nil, runlog.Success, fmt.Sprintf("Finished: %s has joined %s.", prose.JoinAnd(names), c.Name))
	} else {
		log(uuid.Nil, runlog.Success, "Finished: every node is ready.")
	}
	if err := j.finish(ctx, failure); err != nil {
		return j.retryOrFail(ctx, err)
	}
	slog.Info("set up nodes", "cluster", c.Name, "run", job.Args.RunID, "failed", len(failed))
	return nil
}

// waitToJoin waits, before a node joins the cluster, for its control plane to be set up.
func waitToJoin(ctx context.Context, r stageRun, stage string) error {
	if stage != StageJoin {
		return nil
	}
	r.conn.log(runlog.Info, stageTitles[stage]+": waiting for the control plane to be set up.")
	return r.controlPlane.wait(ctx)
}

// stagedRun takes nodes through the stages of a run, a setup's or an upgrade's, recording how each goes.
type stagedRun struct {
	store *Store
	dial  dialFunc
	stage stageFunc
	// wait waits before a stage for what it needs of other nodes; errNotNow leaves the stage, and those after, to a
	// later try, and another error fails it
	wait func(ctx context.Context, r stageRun, stage string) error
}

// errNotNow means a stage didn't start, as the run stopped before the node got to it.
var errNotNow = errors.New("the run stopped before this stage")

// nodeEnd is where a node's stages ended.
type nodeEnd int

const (
	nodeDone nodeEnd = iota
	nodeFailed
	// nodeStopped left a stage to a later try, without failing it
	nodeStopped
)

// runNode takes r's node through its stages, in order, until one fails. It reports where they ended, and an error
// only when it couldn't record how they went.
func (sr stagedRun) runNode(ctx context.Context, r stageRun, signer ssh.Signer, known ssh.PublicKey, left []string, log runlog.Logger) (nodeEnd, error) {
	runID, n := r.runID, r.node
	nodeLog := func(level runlog.Level, message string) { log(n.ID, level, message) }
	target := remote.Target{Address: n.Address, Port: n.SSHPort, User: n.SSHUser}

	nodeLog(runlog.Info, fmt.Sprintf("Connecting to %s on port %d as %s.", target.Address, target.Port, target.User))
	conn, err := connect(ctx, sr.dial, target, signer, known, nodeLog)
	if err != nil {
		// Nothing runs without a login, so the first stage left carries the failure
		message := prose.Sentence(err)
		nodeLog(runlog.Error, message)
		if err := sr.store.startStage(ctx, runID, n.ID, left[0]); err != nil {
			return nodeFailed, err
		}
		return nodeFailed, sr.store.finishStage(ctx, runID, n.ID, left[0], nil, message)
	}
	defer conn.close()
	r.conn = conn

	for _, stage := range left {
		title := stageTitles[stage]
		// What a stage waits for doesn't count against its time limit
		if err := sr.wait(ctx, r, stage); errors.Is(err, errNotNow) {
			return nodeStopped, nil
		} else if err != nil {
			message := prose.Sentence(err)
			nodeLog(runlog.Error, title+": "+message)
			if err := sr.store.startStage(ctx, runID, n.ID, stage); err != nil {
				return nodeFailed, err
			}
			return nodeFailed, sr.store.finishStage(context.WithoutCancel(ctx), runID, n.ID, stage, nil, message)
		}
		if err := sr.store.startStage(ctx, runID, n.ID, stage); err != nil {
			return nodeFailed, err
		}
		nodeLog(runlog.Info, title+": starting.")
		stageCtx, cancel := context.WithTimeout(ctx, stageTimeout)
		changes, err := sr.stage(stageCtx, r, stage)
		cancel()
		for _, change := range changes {
			nodeLog(runlog.Info, change.Summary())
		}
		failure := ""
		if err != nil {
			failure = prose.Sentence(err)
			nodeLog(runlog.Error, title+": "+failure)
		} else if len(changes) == 0 {
			nodeLog(runlog.Success, title+": ready, with nothing to change.")
		} else {
			nodeLog(runlog.Success, fmt.Sprintf("%s: ready, after %s.", title, prose.Plural(len(changes), "change", "changes")))
		}
		// Recorded even as the worker stops, since what the stage changed is what undoing it needs
		if err := sr.store.finishStage(context.WithoutCancel(ctx), runID, n.ID, stage, changes, failure); err != nil {
			return nodeFailed, err
		}
		if failure != "" {
			return nodeFailed, nil
		}
	}
	return nodeDone, nil
}

// runJob is the River job that works a staged run, a setup or an upgrade, which noun names in messages.
type runJob[T river.JobArgs] struct {
	store *Store
	job   *river.Job[T]
	runID uuid.UUID
	noun  string
}

// retryOrFail lets River retry after err, or marks the run failed on its last attempt.
func (j runJob[T]) retryOrFail(ctx context.Context, err error) error {
	if stopped := jobs.Interrupted(ctx, err); stopped != nil {
		return stopped
	}
	if j.job.Attempt < j.job.MaxAttempts {
		return err
	}
	// Even once the job's time is up, or the run would stay running for good
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	message := fmt.Sprintf("Velrod couldn't finish the %s: %v.", j.noun, err)
	j.store.logger(ctx, j.runID)(uuid.Nil, runlog.Error, message)
	return j.giveUp(ctx, message)
}

// giveUp marks the run failed with message and stops River from trying again.
func (j runJob[T]) giveUp(ctx context.Context, message string) error {
	if err := j.store.fail(ctx, j.runID, message); err != nil {
		return err
	}
	return river.JobCancel(errors.New(message))
}

// finish marks the run done, or failed with failure, and completes its job, in one transaction.
func (j runJob[T]) finish(ctx context.Context, failure string) error {
	tx, err := j.store.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	status, errText := RunDone, (*string)(nil)
	if failure != "" {
		status, errText = RunFailed, &failure
	}
	if _, err := tx.Exec(ctx, `UPDATE setup_runs SET status = $2, error = $3, finished_at = now() WHERE id = $1`, j.runID, status, errText); err != nil {
		return err
	}
	if _, err := river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, j.job); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func firstErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func inOrder(c clusters.Cluster, names []string) []string {
	var out []string
	for _, n := range c.Nodes {
		for _, name := range names {
			if n.Name == name {
				out = append(out, name)
			}
		}
	}
	return out
}
