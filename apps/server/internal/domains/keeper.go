package domains

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"k8s.io/client-go/dynamic"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
)

const (
	// lookEvery is how often the Keeper looks for clusters that are due
	lookEvery = time.Second
	// soonAgain is how soon one with something on its way is due again, sometimeAgain one in step, whose certificates renew
	// and whose objects someone may delete, and afterFailure one that couldn't be brought in step or takes no changes now
	soonAgain, sometimeAgain, afterFailure = 2 * time.Second, 5 * time.Minute, 30 * time.Second
	// passTimeout bounds bringing a cluster in step once, and connectTimeout getting to it
	passTimeout, connectTimeout = 2 * time.Minute, 30 * time.Second

	// followFor is how long after a change of a domain what's on its way is followed closely, and settleFor how long it is
	// otherwise, as after a deploy
	followFor, settleFor = 30 * time.Minute, time.Minute
	// A name whose DNS isn't right is looked up every dnsSoon while it's followed, then as often as its cluster is due. One
	// that is, every dnsRight
	dnsSoon, dnsRight = 10 * time.Second, time.Hour
	// lookupsAtOnce is how many names a pass looks up side by side, and lookupsTimeout how long it may take over them all,
	// past what one needs: names it didn't get to wait for the next, rather than hold up what the pass is to change
	lookupsAtOnce  = 10
	lookupsTimeout = lookupTimeout + probeTimeout + time.Second
)

// ClusterGetter reads a cluster with its nodes, as *clusters.Store does.
type ClusterGetter interface {
	Get(ctx context.Context, id uuid.UUID) (clusters.Cluster, error)
}

// Connector connects to a cluster's API server as one of Velrod's accounts, as *kube.ControlPlanes does.
type Connector interface {
	Connect(ctx context.Context, cl clusters.Cluster, a kube.Account) (*kube.Conn, error)
}

// Keeper keeps clusters in step with their services' domains, and reads how each does. A change of them has their cluster
// due at once; otherwise it's due every few minutes, or seconds while something's on its way, and never while it has none.
type Keeper struct {
	pool     *pgxpool.Pool
	clusters ClusterGetter
	connect  Connector
	dns      *checker
	now      func() time.Time
	// lookupsFor is lookupsTimeout, but in tests
	lookupsFor time.Duration
}

// NewKeeper returns a Keeper of the domains in pool, on clusters it connects to as connect does.
func NewKeeper(pool *pgxpool.Pool, clusters ClusterGetter, connect Connector) *Keeper {
	return &Keeper{pool: pool, clusters: clusters, connect: connect, dns: newChecker(), now: time.Now, lookupsFor: lookupsTimeout}
}

// Run keeps them until ctx ends. Workers can do so side by side, as passes over a cluster take turns.
func (k *Keeper) Run(ctx context.Context) {
	visits := map[uuid.UUID]*visit{}
	var wg sync.WaitGroup
	defer func() {
		wg.Wait()
		for _, v := range visits {
			v.leave()
		}
	}()
	tick := time.NewTicker(lookEvery)
	defer tick.Stop()
	for {
		rows, _ := k.pool.Query(ctx, `SELECT cluster_id, domains_due_at FROM gateways WHERE revision IS NOT NULL AND domains_due_at <= now()`)
		var id uuid.UUID
		var due time.Time
		if _, err := pgx.ForEachRow(rows, []any{&id, &due}, func() error {
			if visits[id] == nil {
				visits[id] = &visit{cluster: id}
			}
			if v, due := visits[id], due; v.busy.CompareAndSwap(false, true) {
				wg.Go(func() {
					defer v.busy.Store(false)
					if err := k.keep(ctx, v, due); err != nil && ctx.Err() == nil {
						slog.Warn("couldn't bring a cluster in step with its domains", "cluster", v.cluster, "err", err)
					}
				})
			}
			return nil
		}); err != nil && ctx.Err() == nil {
			slog.Warn("couldn't read which clusters' domains are due", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// visit is the Keeper's to a cluster: its connection, kept while the cluster is due again soon, and since when it's been.
type visit struct {
	cluster uuid.UUID
	busy    atomic.Bool
	conn    *kube.Conn
	since   time.Time
}

func (v *visit) leave() {
	if v.conn != nil {
		v.conn.Close()
		v.conn = nil
	}
}

// keep brings the cluster, which was due then, in step with its domains once, and says when it's due next. What keeps it
// from that is kept for its domains to say.
func (k *Keeper) keep(ctx context.Context, v *visit, due time.Time) (err error) {
	defer jobs.Recover(&err)
	if v.conn == nil {
		v.since = k.now()
	}
	problem := ""
	next, err := k.once(ctx, v)
	switch {
	case ctx.Err() != nil:
		return nil
	case errors.Is(err, errBusy):
		next, err = afterFailure, nil
	case err != nil:
		next, problem = afterFailure, "Velrod couldn't bring the cluster in step with its domains, so it tries again: "+reasonOf(err)
	}
	if next == 0 || next > dnsSoon {
		v.leave()
	}
	// Unless a change since has it due at once
	_, dbErr := k.pool.Exec(ctx, `UPDATE gateways SET domains_problem = NULLIF($4, ''), domains_due_at = now() + NULLIF($3::interval, '0')
		WHERE cluster_id = $1 AND domains_due_at = $2`, v.cluster, due, next, problem)
	return cmp.Or(err, dbErr)
}

func reasonOf(err error) string {
	if e, ok := errors.AsType[*kube.LoginError](err); ok {
		return e.Reason
	}
	return prose.Sentence(err)
}

// once connects to the cluster, unless the visit has, looks its names up and brings it in step. It returns how soon the
// cluster is due again: 0 with no names left, as nothing is until someone changes that.
func (k *Keeper) once(ctx context.Context, v *visit) (time.Duration, error) {
	// First, as an upgrade stops the API server for a while, which is nothing wrong
	if err := takes(ctx, k.pool, v.cluster); err != nil {
		return 0, err
	}
	if v.conn == nil {
		conn, err := k.enter(ctx, v.cluster)
		if err != nil {
			return 0, err
		}
		v.conn = conn
	}
	names, err := k.names(ctx, v.cluster)
	if err != nil {
		return 0, err
	}
	if err := k.lookUp(ctx, v.cluster, names); err != nil {
		return 0, err
	}
	p, err := k.pass(ctx, v.cluster, v.conn.Dynamic, nil)
	if err != nil {
		return 0, err
	}
	now, waiting := k.now(), !p.waiting.IsZero()
	switch {
	case waiting && now.Sub(p.waiting) < followFor, (p.changed || waiting) && now.Sub(v.since) < settleFor:
		return soonAgain, nil
	case slices.ContainsFunc(names, func(n name) bool { return n.followed(now) && (n.DNS == nil || n.DNS.Leads != Here) }):
		return dnsSoon, nil
	case len(names) == 0:
		return 0, nil
	}
	return sometimeAgain, nil
}

// enter connects to the cluster.
func (k *Keeper) enter(ctx context.Context, cluster uuid.UUID) (*kube.Conn, error) {
	cl, err := k.clusters.Get(ctx, cluster)
	if errors.Is(err, clusters.ErrNotFound) {
		return nil, errBusy
	}
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	return k.connect.Connect(ctx, cl, kube.Deployer)
}

// name is one the Keeper looks up: a domain, or with no ID, the cluster's base domain. DNS is what it found last.
type name struct {
	ID       *uuid.UUID
	Hostname string
	DNS      *DNS
	Changed  time.Time
}

// followed is whether someone changed it lately, and so may be waiting for it.
func (n name) followed(now time.Time) bool { return now.Sub(n.Changed) < followFor }

// names are the cluster's.
func (k *Keeper) names(ctx context.Context, cluster uuid.UUID) ([]name, error) {
	rows, _ := k.pool.Query(ctx, `SELECT d.id, d.hostname, d.dns, d.changed_at FROM domains d JOIN environments e ON e.id = d.environment_id WHERE e.cluster_id = $1
		UNION ALL SELECT NULL, base_domain, base_dns, base_changed_at FROM gateways WHERE cluster_id = $1 AND base_domain IS NOT NULL`, cluster)
	return pgx.CollectRows(rows, pgx.RowToStructByPos[name])
}

// lookUp looks up the names that are due, side by side, and records where each leads, in names too.
func (k *Keeper) lookUp(ctx context.Context, cluster uuid.UUID, names []name) error {
	entries, err := entriesOf(ctx, k.pool, []uuid.UUID{cluster})
	if err != nil {
		return err
	}
	at := entries[cluster]
	within, cancel := context.WithTimeout(ctx, k.lookupsFor)
	defer cancel()
	var g jobs.Group
	slots := make(chan struct{}, lookupsAtOnce)
	for i := range names {
		n := &names[i]
		if !k.dueLookup(*n, at.addresses()) {
			continue
		}
		g.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			asked := n.Hostname
			// Unless the name's another by now, as its base domain changed
			record, of := `UPDATE domains SET dns = $3 WHERE id = $1 AND hostname = $2`, n.ID
			if n.ID == nil {
				// Any name under it: one never asked for before, as others remember what they were told of one that was
				asked = "velrod-" + uuid.NewString()[:8] + "." + n.Hostname
				record, of = `UPDATE gateways SET base_dns = $3 WHERE cluster_id = $1 AND base_domain = $2`, &cluster
			}
			if within.Err() != nil {
				return
			}
			found := k.dns.check(within, asked, cluster.String(), at)
			if within.Err() != nil {
				// Cut off, which says nothing of the name
				return
			}
			n.DNS = found
			if _, err := k.pool.Exec(ctx, record, of, n.Hostname, n.DNS); err != nil && ctx.Err() == nil {
				slog.Warn("couldn't record where a domain's DNS leads", "err", err)
			}
		})
	}
	return g.Wait()
}

// dueLookup is whether to look the name up now that its cluster's addresses are those.
func (k *Keeper) dueLookup(n name, cluster []netip.Addr) bool {
	d, now := n.DNS, k.now()
	if d == nil || d.CheckedAt == nil || !slices.Equal(d.Cluster, cluster) {
		return true
	}
	ago := now.Sub(*d.CheckedAt)
	if d.Leads == Here {
		return ago >= dnsRight
	}
	return n.followed(now) && ago >= dnsSoon || ago >= sometimeAgain-dnsSoon
}

// Service is one whose domains are led, where it runs.
type Service struct{ Cluster, Environment, ID uuid.UUID }

// RefusedError is why a cluster doesn't take a change of where a domain's visitors go.
type RefusedError struct{ Hostname, Reason string }

func (e *RefusedError) Error() string {
	return fmt.Sprintf("Visitors of %s can't be sent to the release. %s", e.Hostname, e.Reason)
}

// Lead has the service's domains lead to port from now on, the first of a release whose replicas answer there, or 0 with
// none, over a connection to their cluster. A *RefusedError means the cluster still sends visitors where it did.
func (k *Keeper) Lead(ctx context.Context, c dynamic.Interface, s Service, port int) error {
	var moves bool
	if err := k.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM domains d JOIN service_settings st USING (service_id, environment_id)
		WHERE service_id = $1 AND environment_id = $2 AND st.main_port IS DISTINCT FROM NULLIF($3, 0))`, s.ID, s.Environment, port).Scan(&moves); err != nil {
		return err
	}
	err := errBusy
	if moves {
		// Recorded only once the cluster has it, so a try that fails is made again
		_, err = k.pass(ctx, s.Cluster, c, &handover{s, port})
	}
	if errors.Is(err, errBusy) {
		err = lead(ctx, k.pool, s, port)
	}
	if err != nil {
		return err
	}
	return Soon(ctx, k.pool, s.Cluster)
}

// LeadNowhere records that nothing of the service runs any more, which the Keeper then takes its domains' routes out for.
func LeadNowhere(ctx context.Context, q querier, s Service) error {
	if err := lead(ctx, q, s, 0); err != nil {
		return err
	}
	return Soon(ctx, q, s.Cluster)
}

// lead records the port the service's domains lead to unless they name another, 0 for none.
func lead(ctx context.Context, q querier, s Service, port int) error {
	_, err := q.Exec(ctx, `UPDATE service_settings SET main_port = NULLIF($3, 0) WHERE service_id = $1 AND environment_id = $2`, s.ID, s.Environment, port)
	return err
}
