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
	access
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
	return &Worker{access: newAccess(store, clusters, keys), stage: runStage}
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

// Work takes the run's nodes through their stages and records how it went.
func (w *Worker) Work(ctx context.Context, job *river.Job[Args]) error {
	return runJob[Args]{store: w.store, job: job, runID: job.Args.RunID, noun: "setup"}.guard(ctx, w.work)
}

func (w *Worker) work(ctx context.Context, j runJob[Args]) error {
	sr, err := j.begin(ctx, w.access)
	if sr == nil {
		return err
	}
	c, cp, log, joining := sr.base.cluster, sr.base.controlPlane, sr.log, sr.base.joining

	var todo []nodes.Node
	var names []string
	for _, n := range c.Nodes {
		if len(sr.left[n.ID]) > 0 {
			todo, names = append(todo, n), append(names, n.Name)
		}
	}
	log(uuid.Nil, runlog.Info, fmt.Sprintf("Setting up %s.", prose.JoinAnd(names)))
	// Set up on an earlier try, the control plane is ready for the workers already
	if len(sr.left[cp.node.ID]) == 0 {
		cp.done(true)
	}
	sr.stage, sr.wait = w.stage, waitToJoin
	sr.ended = func(n nodes.Node, ok bool) {
		if n.ID == cp.node.ID {
			cp.done(ok)
		}
	}
	failed, err := sr.each(ctx, todo, sr.left)
	// The workers' join token goes, and CoreDNS rebalances across every node that joined, on this try or an earlier one
	joined, inCluster := 0, 1
	for _, n := range c.Nodes[1:] {
		switch left := sr.left[n.ID]; {
		case len(left) == 0:
			inCluster++
		case slices.Contains(left, StageJoin) && !slices.Contains(failed, n.Name):
			joined++
			inCluster++
		}
	}
	if joining {
		// A node joining on its own counts the nodes the API server has, which other nodes' runs may be adding to
		inCluster = 0
		if joined > 0 {
			var countErr error
			if inCluster, countErr = cp.nodeCount(ctx); countErr != nil {
				log(cp.node.ID, runlog.Warning, "Velrod couldn't count the cluster's nodes, so CoreDNS keeps running where it is: "+prose.Sentence(countErr))
			}
		}
	}
	cp.finish(ctx, inCluster)
	// Stopped part way, by a shutdown, the database or a bug on a node: try again from where it stopped
	if err := firstErr(ctx.Err(), err); err != nil {
		return j.retryOrFail(ctx, err)
	}

	failure, success := "", "Finished: every node is ready."
	if len(failed) > 0 {
		failure = fmt.Sprintf("Setup failed on %s.", prose.JoinAnd(failed))
	} else if joining {
		success = fmt.Sprintf("Finished: %s has joined %s.", prose.JoinAnd(names), c.Name)
	}
	slog.Info("set up nodes", "cluster", c.Name, "run", j.runID, "failed", len(failed))
	return j.end(ctx, log, failure, success)
}

// waitToJoin waits, before a node joins the cluster, for its control plane to be set up.
func waitToJoin(ctx context.Context, r stageRun, stage string) error {
	if stage != StageJoin {
		return nil
	}
	r.conn.log(runlog.Info, stageTitles[stage]+": waiting for the control plane to be set up.")
	return r.controlPlane.wait(ctx)
}

// stagedRun takes a run's nodes through their stages, a setup's or an upgrade's, recording how each goes.
type stagedRun struct {
	store  *Store
	dial   dialFunc
	signer ssh.Signer
	known  map[uuid.UUID]ssh.PublicKey
	log    runlog.Logger
	// left is the stages each node had left as the run began, in order
	left map[uuid.UUID][]string
	// base is what each node's stages run with, but the node and its login
	base  stageRun
	stage stageFunc
	// wait, when set, waits before a stage for what it needs of other nodes, which the stage's time limit doesn't
	// count; ended, when set, hears whether each node's stages got through, even after a bug, for what waits on it
	wait  func(ctx context.Context, r stageRun, stage string) error
	ended func(n nodes.Node, ok bool)
}

// begin marks the run as running and reads what its nodes need: the cluster, Velrod's SSH key, the nodes' host keys and the
// stages each has left. With nothing to go on with, it returns no run, and what the job returns: nil once the run or the
// cluster is gone.
func (j runJob[T]) begin(ctx context.Context, a access) (*stagedRun, error) {
	clusterID, nodeID, err := j.store.begin(ctx, j.runID)
	if errors.Is(err, errRunGone) {
		return nil, nil
	}
	if err != nil {
		return nil, j.retryOrFail(ctx, err)
	}
	c, err := a.clusters.Get(ctx, clusterID)
	if errors.Is(err, clusters.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, j.retryOrFail(ctx, err)
	}
	log := j.store.logger(ctx, j.runID)
	if j.job.Attempt > 1 {
		log(uuid.Nil, runlog.Info, fmt.Sprintf("Trying again, from where it stopped: attempt %d of %d.", j.job.Attempt, j.job.MaxAttempts))
	}
	signer, err := a.keys.Signer(ctx)
	if err != nil {
		// Trying again won't help: the key is missing, or the encryption key doesn't open it
		message := fmt.Sprintf("Velrod couldn't read its SSH key: %v.", err)
		log(uuid.Nil, runlog.Error, message)
		return nil, j.giveUp(ctx, message)
	}
	known, err := nodes.HostKeys(ctx, j.store.pool, c.ID)
	if err != nil {
		return nil, j.retryOrFail(ctx, err)
	}
	left, err := j.store.remaining(ctx, j.runID)
	if err != nil {
		return nil, j.retryOrFail(ctx, err)
	}
	sr := &stagedRun{store: j.store, dial: a.dial, signer: signer, known: known, log: log, left: left}
	// The cluster has one control plane, listed first, which the workers join through, and drain through
	first := c.Nodes[0]
	sr.base = stageRun{cluster: c, runID: j.runID, joining: nodeID != nil, controlPlane: newControlPlane(first, func(ctx context.Context) (*node, error) {
		return sr.connect(ctx, first)
	})}
	return sr, nil
}

// connect logs in to the node, logging to its part of the run's log.
func (sr *stagedRun) connect(ctx context.Context, n nodes.Node) (*node, error) {
	return connect(ctx, sr.dial, targetOf(n), sr.signer, sr.known[n.ID], func(level runlog.Level, message string) { sr.log(n.ID, level, message) })
}

// each takes the nodes through the stages each has in stages, side by side, and returns those that didn't get through,
// in the cluster's order. Its error means the run stopped part way, by the database or a bug on a node.
func (sr *stagedRun) each(ctx context.Context, list []nodes.Node, stages map[uuid.UUID][]string) ([]string, error) {
	var mu sync.Mutex
	var failed []string
	var storeErr error
	var g jobs.Group
	for _, n := range list {
		if len(stages[n.ID]) == 0 {
			continue
		}
		g.Go(func() {
			ok := false
			if sr.ended != nil {
				// Even when it hits a bug, so what waits on it goes on
				defer func() { sr.ended(n, ok) }()
			}
			r := sr.base
			r.node = n
			got, err := sr.runNode(ctx, r, stages[n.ID])
			ok = got && err == nil
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				storeErr = err
			}
			if !ok {
				failed = append(failed, n.Name)
			}
		})
	}
	bug := g.Wait()
	return inOrder(sr.base.cluster, failed), firstErr(storeErr, bug)
}

// runNode takes r's node through its stages left, in order, until one fails. It reports whether they all got
// through, and an error only when it couldn't record how they went.
func (sr *stagedRun) runNode(ctx context.Context, r stageRun, left []string) (bool, error) {
	runID, n := r.runID, r.node
	nodeLog := func(level runlog.Level, message string) { sr.log(n.ID, level, message) }
	target := targetOf(n)

	nodeLog(runlog.Info, fmt.Sprintf("Connecting to %s on port %d as %s.", target.Address, target.Port, target.User))
	conn, err := sr.connect(ctx, n)
	if err != nil {
		// Nothing runs without a login, so the first stage left carries the failure
		message := prose.Sentence(err)
		nodeLog(runlog.Error, message)
		if err := sr.store.startStage(ctx, runID, n.ID, left[0]); err != nil {
			return false, err
		}
		return false, sr.store.finishStage(ctx, runID, n.ID, left[0], nil, message)
	}
	defer conn.close()
	r.conn = conn

	for _, stage := range left {
		title := stageTitles[stage]
		if sr.wait != nil {
			if err := sr.wait(ctx, r, stage); err != nil {
				message := prose.Sentence(err)
				nodeLog(runlog.Error, title+": "+message)
				if err := sr.store.startStage(ctx, runID, n.ID, stage); err != nil {
					return false, err
				}
				return false, sr.store.finishStage(context.WithoutCancel(ctx), runID, n.ID, stage, nil, message)
			}
		}
		if err := sr.store.startStage(ctx, runID, n.ID, stage); err != nil {
			return false, err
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
			return false, err
		}
		if failure != "" {
			return false, nil
		}
	}
	return true, nil
}

// runJob is the River job that works a staged run, such as a setup or an upgrade, which noun names in messages.
type runJob[T river.JobArgs] struct {
	store *Store
	job   *river.Job[T]
	runID uuid.UUID
	noun  string
}

// guard works the job, so that a bug in work fails the run as an error would, rather than leave it unfinished.
func (j runJob[T]) guard(ctx context.Context, work func(context.Context, runJob[T]) error) (err error) {
	var bug error
	defer func() {
		if bug != nil {
			err = j.retryOrFail(ctx, bug)
		}
	}()
	defer jobs.Recover(&bug)
	return work(ctx, j)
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

// end logs how the run went, success unless there's a failure, and finishes it.
func (j runJob[T]) end(ctx context.Context, log runlog.Logger, failure, success string) error {
	if failure != "" {
		log(uuid.Nil, runlog.Error, failure)
	} else {
		log(uuid.Nil, runlog.Success, success)
	}
	if err := j.finish(ctx, failure); err != nil {
		return j.retryOrFail(ctx, err)
	}
	return nil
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
