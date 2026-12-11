package setup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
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
	// backups is every node's backup that's left, which the control plane waits for before anything changes
	backups *barrier
	// slots are the workers' turns: one at a time, or all at once
	slots chan struct{}
	// stopped is set once a worker fails one at a time, so the workers after it don't start
	stopped atomic.Bool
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
	job := j.job
	r, err := w.store.beginUpgrade(ctx, job.Args.RunID)
	if errors.Is(err, errRunGone) {
		return nil
	}
	if err != nil {
		return j.retryOrFail(ctx, err)
	}
	c, err := w.clusters.Get(ctx, r.ClusterID)
	if errors.Is(err, clusters.ErrNotFound) {
		return nil
	}
	if err != nil {
		return j.retryOrFail(ctx, err)
	}
	log := w.store.logger(ctx, r.ID)
	if job.Attempt > 1 {
		log(uuid.Nil, runlog.Info, fmt.Sprintf("Trying again, from where it stopped: attempt %d of %d.", job.Attempt, job.MaxAttempts))
	}
	signer, err := w.keys.Signer(ctx)
	if err != nil {
		message := fmt.Sprintf("Velrod couldn't read its SSH key: %v.", err)
		log(uuid.Nil, runlog.Error, message)
		return j.giveUp(ctx, message)
	}
	known, err := nodes.HostKeys(ctx, w.store.pool, c.ID)
	if err != nil {
		return j.retryOrFail(ctx, err)
	}
	left, err := w.store.remaining(ctx, r.ID)
	if err != nil {
		return j.retryOrFail(ctx, err)
	}

	how := "draining one worker at a time, so its workloads move to the other nodes"
	slots := 1
	if r.Mode == UpgradeAllAtOnce {
		how, slots = "with every worker at once, which stops the workloads until it's done", max(len(c.Nodes)-1, 1)
	}
	log(uuid.Nil, runlog.Info, fmt.Sprintf("Upgrading %s from Kubernetes %s to %s, %s.", c.Name, r.From, r.To, how))
	// The cluster has one control plane, listed first, which the workers drain and wait through
	first := c.Nodes[0]
	cp := newControlPlane(first, func(ctx context.Context) (*node, error) {
		return connect(ctx, w.dial, remote.Target{Address: first.Address, Port: first.SSHPort, User: first.SSHUser}, signer, known[first.ID],
			func(level runlog.Level, message string) { log(first.ID, level, message) })
	})
	backingUp := 0
	for _, n := range c.Nodes {
		if len(left[n.ID]) > 0 && left[n.ID][0] == StageBackup {
			backingUp++
		}
	}
	up := &upgrade{UpgradeRun: r, cluster: c, cp: cp, backups: newBarrier(backingUp), slots: make(chan struct{}, slots)}
	if len(left[first.ID]) == 0 {
		cp.done(true)
	}

	var mu sync.Mutex
	var failed, stopped []string
	var storeErr error
	var wg jobs.Group
	for _, n := range c.Nodes {
		if len(left[n.ID]) == 0 {
			continue
		}
		wg.Go(func() {
			t := &turn{up: up, node: n, backingUp: left[n.ID][0] == StageBackup}
			end := nodeFailed
			defer func() { t.end(end) }()
			if n.ID == first.ID {
				// Even when it hits a bug, so the workers waiting for it go on
				defer func() { cp.done(end == nodeDone) }()
			}
			run := stagedRun{store: w.store, dial: w.dial, wait: t.wait,
				stage: func(ctx context.Context, r stageRun, stage string) ([]Change, error) {
					return w.stage(up, ctx, r, stage)
				}}
			var err error
			end, err = run.runNode(ctx, stageRun{cluster: c, node: n, runID: r.ID, controlPlane: cp}, signer, known[n.ID], left[n.ID], log)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err != nil:
				storeErr = err
			case end == nodeFailed:
				failed = append(failed, n.Name)
			case end == nodeStopped:
				stopped = append(stopped, n.Name)
			}
		})
	}
	bug := wg.Wait()
	cp.finish(ctx, 0)
	// The control plane's release is the cluster's from when it's upgraded, whether or not the workers got there
	if err := w.store.recordRelease(context.WithoutCancel(ctx), r); err != nil {
		storeErr = firstErr(storeErr, err)
	}
	if err := firstErr(ctx.Err(), storeErr, bug); err != nil {
		return j.retryOrFail(ctx, err)
	}

	failure := ""
	if len(failed) > 0 {
		failure = fmt.Sprintf("The upgrade failed on %s.", prose.JoinAnd(inOrder(c, failed)))
		if len(stopped) > 0 {
			failure += fmt.Sprintf(" Velrod stopped before upgrading %s.", prose.JoinAnd(inOrder(c, stopped)))
		}
		log(uuid.Nil, runlog.Error, failure)
	} else {
		log(uuid.Nil, runlog.Success, fmt.Sprintf("Finished: every node of %s runs Kubernetes %s.", c.Name, r.To))
	}
	if err := j.finish(ctx, failure); err != nil {
		return j.retryOrFail(ctx, err)
	}
	slog.Info("upgraded nodes", "cluster", c.Name, "run", r.ID, "to", r.To, "failed", len(failed))
	return nil
}

// turn is one node's part in an upgrade: what its stages wait for, and what it holds while they run.
type turn struct {
	up   *upgrade
	node nodes.Node
	// backingUp is whether its backup is left, which the control plane waits for
	backingUp bool
	backedUp  sync.Once
	// waited is whether its stages after the backup have waited their turn, and slot whether it holds a worker's
	waited, slot bool
}

// wait waits, before the node's first stage after its backup, for what it needs of the other nodes: the control plane
// for every node's backup, and a worker for the control plane, then its turn. It returns errNotNow once the upgrade
// stopped before the node got to it.
func (t *turn) wait(ctx context.Context, r stageRun, stage string) error {
	if stage == StageBackup || t.waited {
		return nil
	}
	t.waited = true
	t.signal(true)
	if t.node.Role == nodes.RoleControlPlane {
		r.conn.log(runlog.Info, "Waiting for every node to be backed up, before anything changes.")
		return t.up.backups.wait(ctx)
	}
	r.conn.log(runlog.Info, "Waiting for the control plane to be upgraded.")
	if err := t.up.cp.wait(ctx); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errNotNow
	}
	if t.up.Mode == UpgradeOneAtATime {
		r.conn.log(runlog.Info, "Waiting for its turn: the workers are upgraded one at a time.")
	}
	select {
	case t.up.slots <- struct{}{}:
		t.slot = true
	case <-ctx.Done():
		return ctx.Err()
	}
	if t.up.stopped.Load() {
		return errNotNow
	}
	return nil
}

// end gives back what the node held once its stages are over: its say in the backups, and its turn, stopping the
// workers after it when it failed one at a time.
func (t *turn) end(end nodeEnd) {
	t.signal(end == nodeDone)
	if end == nodeFailed && t.up.Mode == UpgradeOneAtATime {
		t.up.stopped.Store(true)
	}
	if t.slot {
		<-t.up.slots
	}
}

// signal says whether the node's backup is done, once, if it was left.
func (t *turn) signal(ok bool) {
	if t.backingUp {
		t.backedUp.Do(func() { t.up.backups.done(ok) })
	}
}

// barrier waits for a number of nodes, and says whether each got through.
type barrier struct {
	wg     sync.WaitGroup
	failed atomic.Bool
}

func newBarrier(n int) *barrier {
	b := &barrier{}
	b.wg.Add(n)
	return b
}

func (b *barrier) done(ok bool) {
	if !ok {
		b.failed.Store(true)
	}
	b.wg.Done()
}

// wait waits for every node, and returns errNotNow if one didn't get through.
func (b *barrier) wait(ctx context.Context) error {
	all := make(chan struct{})
	go func() {
		b.wg.Wait()
		close(all)
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-all:
	}
	if b.failed.Load() {
		return errNotNow
	}
	return nil
}
