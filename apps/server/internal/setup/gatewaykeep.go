package setup

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/gateway"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

const (
	keepInterval = time.Minute
	// keepTimeout bounds keeping one cluster's, whose control plane may be out of reach
	keepTimeout = 30 * time.Second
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
	planes   controlPlanes
}

// controlPlanes logs in to clusters' control planes as root, as kube.ControlPlanes does.
type controlPlanes interface {
	LogIn(ctx context.Context, c clusters.Cluster) (*remote.RootLogin, error)
}

// NewKeepWorker returns a KeepWorker for the gateways in store, which it reaches through planes.
func NewKeepWorker(store *Store, clusters ClusterGetter, planes controlPlanes) *KeepWorker {
	return &KeepWorker{store: store, clusters: clusters, planes: planes}
}

// Work keeps each cluster's, side by side. One that can't be reached is kept once it can.
func (w *KeepWorker) Work(ctx context.Context, _ *river.Job[KeepArgs]) error {
	rows, _ := w.store.pool.Query(ctx, `SELECT DISTINCT g.cluster_id FROM gateway_nodes g WHERE `+kept)
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	var g jobs.Group
	for _, id := range ids {
		g.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, keepTimeout)
			defer cancel()
			if err := w.keep(ctx, id); err != nil && ctx.Err() == nil {
				slog.Warn("couldn't keep public traffic coming in", "cluster", id, "error", err)
			}
		})
	}
	return g.Wait()
}

func (w *KeepWorker) keep(ctx context.Context, clusterID uuid.UUID) error {
	c, err := w.clusters.Get(ctx, clusterID)
	if errors.Is(err, clusters.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	cp, err := w.planes.LogIn(ctx, c)
	if err != nil {
		return err
	}
	defer cp.Close()
	out, err := cp.AsRoot(ctx, kubectlVelrod+" get service "+gateway.Workload+` -o 'jsonpath={.metadata.resourceVersion}{"\t"}{.status.loadBalancer.ingress[*].ip}'`, nil)
	// Envoy Gateway makes it again when it's gone
	if err != nil || out.ExitCode != 0 {
		return err
	}
	version, had, _ := strings.Cut(string(out.Stdout), "\t")
	// Read after the Service, and given to that version of it alone, so a run that changes both meanwhile isn't undone
	list, err := w.store.gatewayNodes(ctx, c.ID, kept)
	if err != nil {
		return err
	}
	addresses := addressesOf(list)
	var want []string
	for _, a := range addresses {
		want = append(want, a.String())
	}
	have := strings.Fields(had)
	if len(want) == 0 || slices.Equal(slices.Sorted(slices.Values(have)), slices.Sorted(slices.Values(want))) {
		return nil
	}
	if out, err := cp.AsRoot(ctx, giveAddresses(addresses, version), nil); err != nil || out.ExitCode != 0 {
		return remote.Err(err, out)
	}
	slog.Info("gave the gateway its nodes' addresses again", "cluster", c.Name, "had", prose.JoinAnd(have), "has", prose.JoinAnd(want))
	return nil
}
