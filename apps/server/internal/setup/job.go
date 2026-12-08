package setup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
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
	stage func(ctx context.Context, r stageRun, stage string) ([]Change, error)
}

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
	var bug error
	defer func() {
		if bug != nil {
			err = w.retryOrFail(ctx, job, bug)
		}
	}()
	defer jobs.Recover(&bug)
	return w.work(ctx, job)
}

func (w *Worker) work(ctx context.Context, job *river.Job[Args]) error {
	clusterID, nodeID, err := w.store.begin(ctx, job.Args.RunID)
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
	log := w.store.logger(ctx, job.Args.RunID)
	if job.Attempt > 1 {
		log(uuid.Nil, runlog.Info, fmt.Sprintf("Trying again, from where it stopped: attempt %d of %d.", job.Attempt, job.MaxAttempts))
	}
	signer, err := w.keys.Signer(ctx)
	if err != nil {
		// Trying again won't help: the key is missing, or the encryption key doesn't open it
		message := fmt.Sprintf("Velrod couldn't read its SSH key: %v.", err)
		log(uuid.Nil, runlog.Error, message)
		return w.giveUp(ctx, job, message)
	}
	known, err := nodes.HostKeys(ctx, w.store.pool, c.ID)
	if err != nil {
		return w.retryOrFail(ctx, job, err)
	}
	left, err := w.store.remaining(ctx, job.Args.RunID)
	if err != nil {
		return w.retryOrFail(ctx, job, err)
	}

	var names []string
	for _, n := range c.Nodes {
		if len(left[n.ID]) > 0 {
			names = append(names, n.Name)
		}
	}
	log(uuid.Nil, runlog.Info, fmt.Sprintf("Setting up %s.", joinAnd(names)))
	// The cluster has one control plane, listed first; set up on an earlier try, it's ready for the workers already
	first := c.Nodes[0]
	cp := newControlPlane(first, func(ctx context.Context) (*node, error) {
		return connect(ctx, w.dial, remote.Target{Address: first.Address, Port: first.SSHPort, User: first.SSHUser}, signer, known[first.ID],
			func(level runlog.Level, message string) { log(first.ID, level, message) })
	})
	if len(left[first.ID]) == 0 {
		cp.done(true)
	}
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
			ok, err = w.setUpNode(ctx, stageRun{cluster: c, node: n, runID: job.Args.RunID, controlPlane: cp, joining: nodeID != nil},
				signer, known[n.ID], left[n.ID], log)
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
				log(first.ID, runlog.Warning, "Velrod couldn't count the cluster's nodes, so CoreDNS keeps running where it is: "+sentence(err))
			}
		}
	}
	cp.finish(ctx, inCluster)
	// Stopped part way, by a shutdown, the database or a bug on a node: try again from where it stopped
	if err := firstErr(ctx.Err(), storeErr, bug); err != nil {
		return w.retryOrFail(ctx, job, err)
	}

	failure := ""
	if len(failed) > 0 {
		// Nodes keep the order the cluster lists them in, whichever failed first
		failure = fmt.Sprintf("Setup failed on %s.", joinAnd(inOrder(c, failed)))
		log(uuid.Nil, runlog.Error, failure)
	} else if nodeID != nil {
		log(uuid.Nil, runlog.Success, fmt.Sprintf("Finished: %s has joined %s.", joinAnd(names), c.Name))
	} else {
		log(uuid.Nil, runlog.Success, "Finished: every node is ready.")
	}
	if err := w.store.finish(ctx, job, failure); err != nil {
		return w.retryOrFail(ctx, job, err)
	}
	slog.Info("set up nodes", "cluster", c.Name, "run", job.Args.RunID, "failed", len(failed))
	return nil
}

// setUpNode takes r's node through its stages, in order, until one fails. It reports whether they all succeeded, and
// an error only when it couldn't record how they went.
func (w *Worker) setUpNode(ctx context.Context, r stageRun, signer ssh.Signer, known ssh.PublicKey, left []string, log runlog.Logger) (bool, error) {
	runID, n, cp := r.runID, r.node, r.controlPlane
	nodeLog := func(level runlog.Level, message string) { log(n.ID, level, message) }
	target := remote.Target{Address: n.Address, Port: n.SSHPort, User: n.SSHUser}

	nodeLog(runlog.Info, fmt.Sprintf("Connecting to %s on port %d as %s.", target.Address, target.Port, target.User))
	conn, err := connect(ctx, w.dial, target, signer, known, nodeLog)
	if err != nil {
		// Nothing runs without a login, so the first stage left carries the failure
		message := sentence(err)
		nodeLog(runlog.Error, message)
		if err := w.store.startStage(ctx, runID, n.ID, left[0]); err != nil {
			return false, err
		}
		return false, w.store.finishStage(ctx, runID, n.ID, left[0], nil, message)
	}
	defer conn.close()
	r.conn = conn

	for _, stage := range left {
		title := stageTitles[stage]
		// Joining waits for the control plane, which its time limit doesn't count
		if stage == StageJoin {
			nodeLog(runlog.Info, title+": waiting for the control plane to be set up.")
			if err := cp.wait(ctx); err != nil {
				message := sentence(err)
				nodeLog(runlog.Error, title+": "+message)
				if err := w.store.startStage(ctx, runID, n.ID, stage); err != nil {
					return false, err
				}
				return false, w.store.finishStage(context.WithoutCancel(ctx), runID, n.ID, stage, nil, message)
			}
		}
		if err := w.store.startStage(ctx, runID, n.ID, stage); err != nil {
			return false, err
		}
		nodeLog(runlog.Info, title+": starting.")
		stageCtx, cancel := context.WithTimeout(ctx, stageTimeout)
		changes, err := w.stage(stageCtx, r, stage)
		cancel()
		for _, change := range changes {
			nodeLog(runlog.Info, change.Summary())
		}
		failure := ""
		if err != nil {
			failure = sentence(err)
			nodeLog(runlog.Error, title+": "+failure)
		} else if len(changes) == 0 {
			nodeLog(runlog.Success, title+": ready, with nothing to change.")
		} else {
			nodeLog(runlog.Success, fmt.Sprintf("%s: ready, after %s.", title, plural(len(changes), "change", "changes")))
		}
		// Recorded even as the worker stops, since what the stage changed is what undoing it needs
		if err := w.store.finishStage(context.WithoutCancel(ctx), runID, n.ID, stage, changes, failure); err != nil {
			return false, err
		}
		if failure != "" {
			return false, nil
		}
	}
	return true, nil
}

// retryOrFail lets River retry after err, or marks the run failed on its last attempt.
func (w *Worker) retryOrFail(ctx context.Context, job *river.Job[Args], err error) error {
	if stopped := jobs.Interrupted(ctx, err); stopped != nil {
		return stopped
	}
	if job.Attempt < job.MaxAttempts {
		return err
	}
	// Even once the job's time is up, or the run would stay running for good
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	message := fmt.Sprintf("Velrod couldn't finish the setup: %v.", err)
	w.store.logger(ctx, job.Args.RunID)(uuid.Nil, runlog.Error, message)
	return w.giveUp(ctx, job, message)
}

// giveUp marks the run failed with message and stops River from trying again.
func (w *Worker) giveUp(ctx context.Context, job *river.Job[Args], message string) error {
	if err := w.store.fail(ctx, job.Args.RunID, message); err != nil {
		return err
	}
	return river.JobCancel(errors.New(message))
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

// sentence makes an error read as a sentence: capitalized, ending in a full stop.
func sentence(err error) string {
	s := err.Error()
	if s == "" {
		return s
	}
	s = strings.ToUpper(s[:1]) + s[1:]
	// kubectl's own sentences can end in a question mark
	if !strings.ContainsAny(s[len(s)-1:], ".?!") {
		s += "."
	}
	return s
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

// joinAnd lists items as "a, b and c".
func joinAnd(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}
