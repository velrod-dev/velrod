package setup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/velrod-dev/velrod/apps/server/internal/domains"
	"github.com/velrod-dev/velrod/apps/server/internal/gateway"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

// GatewayWorker works the gateway's runs: it checks the nodes public traffic comes in through, side by side, then puts
// what it needs in the cluster from the control plane, or with no nodes, takes it out from there.
type GatewayWorker struct {
	river.WorkerDefaults[GatewayArgs]
	store    *Store
	clusters ClusterGetter
	keys     SignerSource
	dial     dialFunc
	// reach requests a node's address from where Velrod runs; a test replaces it
	reach func(ctx context.Context, address netip.Addr) error
}

// NewGatewayWorker returns a GatewayWorker that records runs in store.
func NewGatewayWorker(store *Store, clusters ClusterGetter, keys SignerSource) *GatewayWorker {
	return &GatewayWorker{store: store, clusters: clusters, keys: keys, dial: dialSSH, reach: reachAddress}
}

// Timeout leaves a minute beyond the longest the stages take: the nodes', side by side, then the control plane's.
func (w *GatewayWorker) Timeout(*river.Job[GatewayArgs]) time.Duration {
	return time.Duration(1+len(gatewayStages))*stageTimeout + time.Minute
}

// Work takes the run's nodes through their stages and records how it went. A bug in it fails the run as an error would,
// rather than leave it unfinished.
func (w *GatewayWorker) Work(ctx context.Context, job *river.Job[GatewayArgs]) (err error) {
	j := runJob[GatewayArgs]{store: w.store, job: job, runID: job.Args.RunID, noun: "run"}
	var bug error
	defer func() {
		if bug != nil {
			err = j.retryOrFail(ctx, bug)
		}
	}()
	defer jobs.Recover(&bug)
	return w.work(ctx, j)
}

func (w *GatewayWorker) work(ctx context.Context, j runJob[GatewayArgs]) error {
	clusterID, _, err := w.store.begin(ctx, j.runID)
	if errors.Is(err, errRunGone) {
		return nil
	}
	if err != nil {
		return j.retryOrFail(ctx, err)
	}
	sr, err := j.prepare(ctx, w.clusters, w.keys, w.dial, clusterID)
	if sr == nil {
		return err
	}
	c := sr.base.cluster
	list, err := w.store.gatewayNodes(ctx, c.ID, picked)
	if err != nil {
		return j.retryOrFail(ctx, err)
	}
	put, err := w.store.addOns(ctx, c.ID)
	if err != nil {
		return j.retryOrFail(ctx, err)
	}
	// What it's doing, how it ends, and what the cluster then has
	doing, done, revision := "Bringing public traffic into %s.", "Finished: %s takes public traffic.", &gateway.Revision
	if len(list) == 0 {
		doing, done, revision = "Taking public traffic out of %s, with what Velrod put there for it.", "Finished: no public traffic comes into %s any more.", nil
	}
	sr.log(uuid.Nil, runlog.Info, fmt.Sprintf(doing, c.Name))
	sr.stage = (&gatewayRun{store: w.store, addOns: put, reach: w.reach}).runStage

	// The nodes' own stage first, so nothing changes in the cluster until each can take it
	ports, rest := map[uuid.UUID][]string{}, map[uuid.UUID][]string{}
	for id, left := range sr.left {
		if len(left) > 0 && left[0] == StagePorts {
			ports[id], left = left[:1], left[1:]
		}
		rest[id] = left
	}
	failed, err := sr.each(ctx, c.Nodes, ports)
	if err == nil && len(failed) == 0 {
		failed, err = sr.each(ctx, c.Nodes[:1], rest)
	}
	if err := firstErr(ctx.Err(), err); err != nil {
		return j.retryOrFail(ctx, err)
	}

	failure := ""
	if len(failed) > 0 {
		failure = fmt.Sprintf("Velrod couldn't finish it: a stage failed on %s.", prose.JoinAnd(failed))
		sr.log(uuid.Nil, runlog.Error, failure)
	} else {
		if err := w.store.recordGateway(ctx, c.ID, revision); err != nil {
			return j.retryOrFail(ctx, err)
		}
		sr.log(uuid.Nil, runlog.Success, fmt.Sprintf(done, c.Name))
	}
	if err := j.finish(ctx, failure); err != nil {
		return j.retryOrFail(ctx, err)
	}
	slog.Info("changed how public traffic comes in", "cluster", c.Name, "nodes", len(list), "run", j.runID, "failed", len(failed))
	return nil
}

// recordGateway records what a run left in the cluster: this Velrod's revision of it, which its domains go in next, or nil
// for nothing.
func (s *Store) recordGateway(ctx context.Context, clusterID uuid.UUID, revision *string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `WITH g AS (UPDATE gateways SET revision = $2, there = $2::text IS NOT NULL WHERE cluster_id = $1)
			DELETE FROM gateway_nodes WHERE cluster_id = $1 AND $2::text IS NULL`, clusterID, revision); err != nil {
			return err
		}
		if revision == nil {
			return domains.Lost(ctx, tx, clusterID)
		}
		return domains.Soon(ctx, tx, clusterID)
	})
}
