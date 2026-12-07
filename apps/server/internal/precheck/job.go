package precheck

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
)

// Args is the job that works one run.
type Args struct {
	RunID uuid.UUID `json:"runId"`
	// Fixing is whether the run applies fixes before it checks, which can take minutes
	Fixing bool `json:"fixing,omitempty"`
}

func (Args) Kind() string { return "precheck" }

// InsertOpts gives a run two more tries after a database error; problems on the nodes are results, not errors.
func (Args) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 3} }

// ClusterGetter reads a cluster with its nodes.
type ClusterGetter interface {
	Get(ctx context.Context, id uuid.UUID) (clusters.Cluster, error)
}

// SignerSource gives Velrod's SSH key for logging in to nodes.
type SignerSource interface {
	Signer(ctx context.Context) (ssh.Signer, error)
}

// Worker works runs: it checks the nodes and stores what it found.
type Worker struct {
	river.WorkerDefaults[Args]
	store    *Store
	clusters ClusterGetter
	keys     SignerSource
	// check is CheckNodes, checkJoining CheckJoiningNode, and fix ApplyFixes, unless a test replaces them
	check        func(ctx context.Context, signer ssh.Signer, c clusters.Cluster, known map[uuid.UUID]ssh.PublicKey, log Logger) []NodeReport
	checkJoining func(ctx context.Context, signer ssh.Signer, c clusters.Cluster, nodeID uuid.UUID, known map[uuid.UUID]ssh.PublicKey, log Logger) []NodeReport
	fix          func(ctx context.Context, signer ssh.Signer, c clusters.Cluster, known map[uuid.UUID]ssh.PublicKey, fixes []RunFix, log Logger) Applied
}

// NewWorker returns a Worker that stores results in store.
func NewWorker(store *Store, clusters ClusterGetter, keys SignerSource) *Worker {
	return &Worker{store: store, clusters: clusters, keys: keys, check: CheckNodes, checkJoining: CheckJoiningNode, fix: ApplyFixes}
}

// Timeout leaves a minute beyond the nodes' own limits, which they share since they run in parallel.
func (w *Worker) Timeout(job *river.Job[Args]) time.Duration {
	if job.Args.Fixing {
		return fixTimeout + nodeTimeout + time.Minute
	}
	return nodeTimeout + time.Minute
}

// Work applies the run's fixes, if it has any, checks the run's cluster and stores the results. A bug in it fails the run as an error would, rather than leave it unfinished.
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
	clusterID, nodeID, fixes, err := w.store.begin(ctx, job.Args.RunID)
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
		log(uuid.Nil, LevelInfo, fmt.Sprintf("Trying again: attempt %d of %d.", job.Attempt, job.MaxAttempts))
	}
	signer, err := w.keys.Signer(ctx)
	if err != nil {
		// Trying again won't help: the key is missing, or the encryption key doesn't open it
		message := fmt.Sprintf("Velrod couldn't read its SSH key: %v.", err)
		log(uuid.Nil, LevelError, message)
		return w.giveUp(ctx, job, message)
	}
	known, err := nodes.HostKeys(ctx, w.store.pool, c.ID)
	if err != nil {
		return w.retryOrFail(ctx, job, err)
	}

	if len(fixes) > 0 {
		// Each fix is safe to run again, so a retried run runs them again rather than guess how far the last got
		log(uuid.Nil, LevelInfo, fmt.Sprintf("Running %s, as allowed.", plural(len(fixes), "fix", "fixes")))
		applied := w.fix(ctx, signer, c, known, fixes, log)
		// Even when the worker is stopping: a retry needs the nodes' new host keys to log in, and a rollback undoes what ran
		record, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		for id, key := range applied.Renewed {
			if err := nodes.ReplaceHostKey(record, w.store.pool, id, key); err != nil {
				cancel()
				return w.retryOrFail(ctx, job, fmt.Errorf("record node %s's new host key: %w", id, err))
			}
			known[id] = key
		}
		for _, i := range applied.Ran {
			fixes[i].Ran = true
		}
		err := w.store.recordFixes(record, job.Args.RunID, fixes)
		cancel()
		if err != nil {
			return w.retryOrFail(ctx, job, fmt.Errorf("record which fixes ran: %w", err))
		}
		if err := ctx.Err(); err != nil {
			return w.retryOrFail(ctx, job, err)
		}
	}
	var reports []NodeReport
	if nodeID == nil {
		log(uuid.Nil, LevelInfo, fmt.Sprintf("Checking %s.", nodeNames(c.Nodes)))
		reports = w.check(ctx, signer, c, known, log)
	} else if i := slices.IndexFunc(c.Nodes, func(n nodes.Node) bool { return n.ID == *nodeID }); i != -1 {
		log(uuid.Nil, LevelInfo, fmt.Sprintf("Checking %s, which joins %s.", c.Nodes[i].Name, c.Name))
		reports = w.checkJoining(ctx, signer, c, *nodeID, known, log)
	}
	// Stopped part way, as when the worker shuts down: results from then would be misleading, so try later
	if err := ctx.Err(); err != nil {
		return w.retryOrFail(ctx, job, err)
	}
	passed, warnings, failed := tally(reports)
	// Before the run is marked done, which tells readers of the log that it's complete
	log(uuid.Nil, summaryLevel(warnings, failed), fmt.Sprintf("Finished: %d passed, %s and %d failed.", passed, plural(warnings, "warning", "warnings"), failed))
	if err := w.store.finish(ctx, job, reports); err != nil {
		return w.retryOrFail(ctx, job, err)
	}
	slog.Info("checked nodes", "cluster", c.Name, "run", job.Args.RunID, "passed", passed, "warnings", warnings, "failed", failed)
	return nil
}

// nodeNames names the nodes, like "control-plane-1 and worker-1".
func nodeNames(list []nodes.Node) string {
	names := make([]string, len(list))
	for i, n := range list {
		names[i] = n.Name
	}
	return joinAnd(names)
}

func summaryLevel(warnings, failed int) Level {
	switch {
	case failed > 0:
		return LevelError
	case warnings > 0:
		return LevelWarning
	}
	return LevelSuccess
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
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
	message := fmt.Sprintf("Velrod couldn't finish the checks: %v.", err)
	w.store.logger(ctx, job.Args.RunID)(uuid.Nil, LevelError, message)
	return w.giveUp(ctx, job, message)
}

// giveUp marks the run failed with message and stops River from trying again.
func (w *Worker) giveUp(ctx context.Context, job *river.Job[Args], message string) error {
	if err := w.store.fail(ctx, job.Args.RunID, message); err != nil {
		return err
	}
	return river.JobCancel(errors.New(message))
}

func tally(reports []NodeReport) (passed, warnings, failed int) {
	for _, report := range reports {
		for _, r := range report.Results {
			switch r.Status {
			case Passed:
				passed++
			case Warning:
				warnings++
			case Failed:
				failed++
			}
		}
	}
	return passed, warnings, failed
}
