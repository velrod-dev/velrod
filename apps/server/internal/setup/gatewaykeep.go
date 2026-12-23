package setup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/gateway"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

const (
	keepInterval = time.Minute
	// keepTimeout bounds keeping one cluster's, whose control plane may be out of reach
	keepTimeout = 30 * time.Second
	// keepAtOnce is how many clusters are kept side by side
	keepAtOnce = 8
)

// KeepArgs is the periodic job that keeps public traffic coming into clusters at their nodes' addresses.
type KeepArgs struct{}

func (KeepArgs) Kind() string { return "gateway-keep" }

// InsertOpts tries once, since the next comes soon.
func (KeepArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 1} }

// KeepPeriodic keeps every minute, and when the worker starts.
func KeepPeriodic() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(keepInterval), func() (river.JobArgs, *river.InsertOpts) { return KeepArgs{}, nil },
		&river.PeriodicJobOpts{ID: KeepArgs{}.Kind(), RunOnStart: true})
}

// KeepWorker is the load balancer's controller for the gateways' Services: it gives a Service its nodes' addresses again
// when it lost them, as one deleted and made again has, and takes out those of a node that left.
type KeepWorker struct {
	river.WorkerDefaults[KeepArgs]
	store    *Store
	clusters ClusterGetter
	keys     SignerSource
	dial     dialFunc
}

// NewKeepWorker returns a KeepWorker for the gateways in store.
func NewKeepWorker(store *Store, clusters ClusterGetter, keys SignerSource) *KeepWorker {
	return &KeepWorker{store: store, clusters: clusters, keys: keys, dial: dialSSH}
}

// Timeout is as long as every cluster out of reach would take.
func (w *KeepWorker) Timeout(*river.Job[KeepArgs]) time.Duration { return 10 * time.Minute }

// Work keeps each cluster's that a run got through, but for those something is changing now. One that can't be reached
// is kept once it can.
func (w *KeepWorker) Work(ctx context.Context, _ *river.Job[KeepArgs]) error {
	rows, _ := w.store.pool.Query(ctx, `SELECT cluster_id FROM gateways g WHERE wanted AND revision IS NOT NULL
		AND NOT EXISTS (SELECT 1 FROM setup_runs r WHERE r.cluster_id = g.cluster_id AND r.node_id IS NULL AND r.status IN ('queued', 'running'))
		AND NOT EXISTS (SELECT 1 FROM rollbacks b WHERE b.cluster_id = g.cluster_id AND b.node_id IS NULL AND b.status IN ('queued', 'running'))`)
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil || len(ids) == 0 {
		return err
	}
	signer, err := w.keys.Signer(ctx)
	if err != nil {
		return err
	}
	var g jobs.Group
	turn := make(chan struct{}, keepAtOnce)
	for _, id := range ids {
		g.Go(func() {
			turn <- struct{}{}
			defer func() { <-turn }()
			ctx, cancel := context.WithTimeout(ctx, keepTimeout)
			defer cancel()
			if err := w.keep(ctx, id, signer); err != nil && ctx.Err() == nil {
				slog.Warn("couldn't keep public traffic coming in", "cluster", id, "error", err)
			}
		})
	}
	return g.Wait()
}

func (w *KeepWorker) keep(ctx context.Context, clusterID uuid.UUID, signer ssh.Signer) error {
	c, err := w.clusters.Get(ctx, clusterID)
	if errors.Is(err, clusters.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	list, err := w.store.gatewayNodes(ctx, c.ID)
	if err != nil {
		return err
	}
	known, err := nodes.HostKeys(ctx, w.store.pool, c.ID)
	if err != nil {
		return err
	}
	var want []netip.Addr
	for _, n := range list {
		want = append(want, n.Addresses...)
	}
	cp := c.Nodes[0]
	conn, err := connect(ctx, w.dial, targetOf(cp), signer, known[cp.ID], func(runlog.Level, string) {})
	if err != nil {
		return err
	}
	defer conn.close()
	out, there, err := conn.read(ctx, kubectlVelrod+" get service "+gateway.Workload+" -o 'jsonpath={.status.loadBalancer.ingress[*].ip}'")
	// Envoy Gateway makes it again when it's gone
	if err != nil || !there {
		return err
	}
	have := strings.Fields(out)
	if len(want) == 0 || len(have) == len(want) && !slices.ContainsFunc(want, func(a netip.Addr) bool { return !slices.Contains(have, a.String()) }) {
		return nil
	}
	if err := conn.change(ctx, kubectlVelrod+" patch service "+gateway.Workload+" --subresource=status --type=merge -p "+remote.Quote(gateway.Status(want)), ""); err != nil {
		return err
	}
	slog.Info("gave the gateway its nodes' addresses again", "cluster", c.Name, "had", fmt.Sprint(have), "has", addressList(want))
	return nil
}
