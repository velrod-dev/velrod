package setup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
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
	stage func(ctx context.Context, conn *node, c clusters.Cluster, n nodes.Node, runID uuid.UUID, stage string) ([]Change, error)
}

// NewWorker returns a Worker that records runs in store.
func NewWorker(store *Store, clusters ClusterGetter, keys SignerSource) *Worker {
	return &Worker{store: store, clusters: clusters, keys: keys, dial: dialSSH, stage: runStage}
}

func runStage(ctx context.Context, conn *node, c clusters.Cluster, n nodes.Node, runID uuid.UUID, stage string) ([]Change, error) {
	switch stage {
	case StagePackages:
		return installPackages(ctx, conn, c, runID)
	case StageControlPlane:
		return createControlPlane(ctx, conn, c, n, runID)
	case StagePodNetwork:
		return installPodNetwork(ctx, conn, c, n, runID)
	}
	return nil, fmt.Errorf("unknown stage %q", stage)
}

// Timeout leaves a minute beyond the limits of the node with the most stages, since the nodes run in parallel.
func (w *Worker) Timeout(*river.Job[Args]) time.Duration {
	most := 0
	for _, ids := range stages {
		most = max(most, len(ids))
	}
	return time.Duration(most)*stageTimeout + time.Minute
}

// Work takes the run's nodes through their stages and records how it went.
func (w *Worker) Work(ctx context.Context, job *river.Job[Args]) error {
	clusterID, err := w.store.begin(ctx, job.Args.RunID)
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
	var mu sync.Mutex
	var failed []string
	var storeErr error
	var wg sync.WaitGroup
	for _, n := range c.Nodes {
		if len(left[n.ID]) == 0 {
			continue
		}
		wg.Go(func() {
			ok, err := w.setUpNode(ctx, job.Args.RunID, c, n, signer, known[n.ID], left[n.ID], log)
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
	// Stopped part way, as when the worker shuts down, or the database failed: try again from where it stopped
	if err := firstErr(ctx.Err(), storeErr); err != nil {
		return w.retryOrFail(ctx, job, err)
	}

	failure := ""
	if len(failed) > 0 {
		// Nodes keep the order the cluster lists them in, whichever failed first
		failure = fmt.Sprintf("Setup failed on %s.", joinAnd(inOrder(c, failed)))
		log(uuid.Nil, runlog.Error, failure)
	} else {
		log(uuid.Nil, runlog.Success, "Finished: every node is ready.")
	}
	if err := w.store.finish(ctx, job, failure); err != nil {
		return w.retryOrFail(ctx, job, err)
	}
	slog.Info("set up nodes", "cluster", c.Name, "run", job.Args.RunID, "failed", len(failed))
	return nil
}

// setUpNode takes the node through its stages, in order, until one fails. It reports whether they all succeeded, and
// an error only when it couldn't record how they went.
func (w *Worker) setUpNode(ctx context.Context, runID uuid.UUID, c clusters.Cluster, n nodes.Node, signer ssh.Signer, known ssh.PublicKey,
	left []string, log runlog.Logger) (bool, error) {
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

	for _, stage := range left {
		title := stageTitles[stage]
		if err := w.store.startStage(ctx, runID, n.ID, stage); err != nil {
			return false, err
		}
		nodeLog(runlog.Info, title+": starting.")
		stageCtx, cancel := context.WithTimeout(ctx, stageTimeout)
		changes, err := w.stage(stageCtx, conn, c, n, runID, stage)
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
	if job.Attempt < job.MaxAttempts {
		return err
	}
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
	if !strings.HasSuffix(s, ".") {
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
