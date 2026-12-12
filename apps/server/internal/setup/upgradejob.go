package setup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

// UpgradeWorker works upgrades: it backs every node up, upgrades the control plane, then the workers, one at a time
// or all at once, and records how each stage went.
type UpgradeWorker struct {
	river.WorkerDefaults[UpgradeArgs]
	store    *Store
	clusters ClusterGetter
	keys     SignerSource
	dial     dialFunc
	// stage runs one stage of an upgrade on a node; a test replaces it
	stage func(u *upgrade, ctx context.Context, r stageRun, stage string) ([]Change, error)
}

// NewUpgradeWorker returns an UpgradeWorker that records upgrades in store.
func NewUpgradeWorker(store *Store, clusters ClusterGetter, keys SignerSource) *UpgradeWorker {
	return &UpgradeWorker{store: store, clusters: clusters, keys: keys, dial: dialSSH, stage: (*upgrade).runStage}
}

// Timeout leaves a minute beyond the longest the stages take: the backups, side by side, the control plane's two
// stages, then the workers' two, one worker after another or all at once.
func (w *UpgradeWorker) Timeout(job *river.Job[UpgradeArgs]) time.Duration {
	turns := 1
	if job.Args.Mode == UpgradeOneAtATime {
		turns = max(job.Args.Workers, 1)
	}
	return time.Duration(3+2*turns)*stageTimeout + time.Minute
}

// upgrade is one run of an upgrade, as its stages see it.
type upgrade struct {
	UpgradeRun
	cluster clusters.Cluster
	cp      *controlPlane
}

// Work takes the upgrade's nodes through their stages and records how it went. A bug in it fails the run as an error
// would, rather than leave it unfinished.
func (w *UpgradeWorker) Work(ctx context.Context, job *river.Job[UpgradeArgs]) (err error) {
	j := runJob[UpgradeArgs]{store: w.store, job: job, runID: job.Args.RunID, noun: "upgrade"}
	var bug error
	defer func() {
		if bug != nil {
			err = j.retryOrFail(ctx, bug)
		}
	}()
	defer jobs.Recover(&bug)
	return w.work(ctx, j)
}

func (w *UpgradeWorker) work(ctx context.Context, j runJob[UpgradeArgs]) error {
	r, err := w.store.beginUpgrade(ctx, j.runID)
	if errors.Is(err, errRunGone) {
		return nil
	}
	if err != nil {
		return j.retryOrFail(ctx, err)
	}
	sr, err := j.prepare(ctx, w.clusters, w.keys, w.dial, r.ClusterID)
	if sr == nil {
		return err
	}
	c := sr.base.cluster
	how := "draining one worker at a time, so its workloads move to the other nodes"
	if r.Mode == UpgradeAllAtOnce {
		how = "with every worker at once, which stops the workloads until it's done"
	}
	sr.log(uuid.Nil, runlog.Info, fmt.Sprintf("Upgrading %s from Kubernetes %s to %s, %s.", c.Name, r.From, r.To, how))
	up := &upgrade{UpgradeRun: r, cluster: c, cp: sr.base.controlPlane}
	sr.stage = func(ctx context.Context, rn stageRun, stage string) ([]Change, error) {
		return w.stage(up, ctx, rn, stage)
	}
	failed, stopped, err := up.run(ctx, sr)
	up.cp.finish(ctx, 0)
	// The control plane's release is the cluster's from when it's upgraded, whether or not the workers got there
	if recordErr := w.store.recordRelease(context.WithoutCancel(ctx), r); recordErr != nil {
		err = firstErr(err, recordErr)
	}
	if err := firstErr(ctx.Err(), err); err != nil {
		return j.retryOrFail(ctx, err)
	}

	failure := ""
	if len(failed) > 0 {
		failure = fmt.Sprintf("The upgrade failed on %s.", prose.JoinAnd(failed))
		if len(stopped) > 0 {
			failure += fmt.Sprintf(" Velrod stopped before upgrading %s.", prose.JoinAnd(stopped))
		}
		sr.log(uuid.Nil, runlog.Error, failure)
	} else {
		sr.log(uuid.Nil, runlog.Success, fmt.Sprintf("Finished: every node of %s runs Kubernetes %s.", c.Name, r.To))
	}
	if err := j.finish(ctx, failure); err != nil {
		return j.retryOrFail(ctx, err)
	}
	slog.Info("upgraded nodes", "cluster", c.Name, "run", r.ID, "to", r.To, "failed", len(failed))
	return nil
}

// phase is nodes that go through their stages side by side, each through those it has in the phase.
type phase struct {
	nodes  []nodes.Node
	stages map[uuid.UUID][]string
}

// run takes the nodes through the upgrade a phase at a time, each once the one before got through: every node's
// backup, side by side, so nothing changes until each has one; then the control plane; then the workers, all at once
// or one at a time. It stops at the first phase a node fails in, and returns the nodes that failed and those it
// stopped before, in the cluster's order. Its error means the run stopped part way.
func (u *upgrade) run(ctx context.Context, sr *stagedRun) (failed, stopped []string, err error) {
	backups, rest := map[uuid.UUID][]string{}, map[uuid.UUID][]string{}
	for id, left := range sr.left {
		if len(left) > 0 && left[0] == StageBackup {
			backups[id], left = left[:1], left[1:]
		}
		rest[id] = left
	}
	all, workers := u.cluster.Nodes, u.cluster.Nodes[1:]
	phases := []phase{{all, backups}, {all[:1], rest}}
	if u.Mode == UpgradeAllAtOnce {
		phases = append(phases, phase{workers, rest})
	} else {
		for i := range workers {
			phases = append(phases, phase{workers[i : i+1], rest})
		}
	}
	for i, p := range phases {
		if failed, err = sr.each(ctx, p.nodes, p.stages); err != nil || len(failed) > 0 {
			for _, later := range phases[i+1:] {
				for _, n := range later.nodes {
					if len(later.stages[n.ID]) > 0 && !slices.Contains(failed, n.Name) && !slices.Contains(stopped, n.Name) {
						stopped = append(stopped, n.Name)
					}
				}
			}
			return failed, inOrder(u.cluster, stopped), err
		}
	}
	return nil, nil, nil
}
