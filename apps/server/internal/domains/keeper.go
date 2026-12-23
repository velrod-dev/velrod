package domains

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/gateway"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

const (
	// lookEvery is how often the Keeper looks for clusters that are due
	lookEvery = time.Second
	// soonAgain is how soon one with something on its way is due again, sometimeAgain one in step, whose certificates renew
	// and whose objects someone may delete, and afterFailure one that couldn't be brought in step
	soonAgain, sometimeAgain, afterFailure = 2 * time.Second, 5 * time.Minute, 30 * time.Second
	// passTimeout bounds bringing a cluster in step once, and connectTimeout getting to it
	passTimeout, connectTimeout = 2 * time.Minute, 30 * time.Second

	// followFor is how long after a change of a domain what's on its way is followed closely, and settleFor how long it is
	// otherwise, as after a deploy
	followFor, settleFor = 30 * time.Minute, time.Minute
	// A name whose DNS isn't right is looked up every dnsSoon while it's followed, then as often as its cluster is due. One
	// that is, every dnsRight
	dnsSoon, dnsRight = 10 * time.Second, time.Hour
	// lookupsAtOnce is how many names a pass looks up side by side
	lookupsAtOnce = 10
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
// due at once; otherwise it's due every few minutes, or seconds while something's on its way.
type Keeper struct {
	pool     *pgxpool.Pool
	clusters ClusterGetter
	connect  Connector
	dns      *checker
	now      func() time.Time
}

// NewKeeper returns a Keeper of the domains in pool, on clusters it connects to as connect does.
func NewKeeper(pool *pgxpool.Pool, clusters ClusterGetter, connect Connector) *Keeper {
	return &Keeper{pool: pool, clusters: clusters, connect: connect, dns: newChecker(), now: time.Now}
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
	next, problem := sometimeAgain, ""
	p, err := k.once(ctx, v)
	switch {
	case ctx.Err() != nil:
		return nil
	case err != nil:
		// With no names to bring back, it's no hurry
		if names, countErr := k.names(ctx, v.cluster); countErr != nil || names > 0 {
			next = afterFailure
		}
		if busy := errors.Is(err, errBusy); busy {
			err = nil
		} else {
			problem = "Velrod couldn't bring the cluster in step with its domains, so it tries again: " + reasonOf(err)
		}
	case p.changed, p.followed, p.waiting && k.now().Sub(v.since) < settleFor:
		next = soonAgain
	case p.looking:
		next = dnsSoon
	}
	if err != nil || next > dnsSoon {
		v.leave()
	}
	// Unless a change since has it due at once
	_, dbErr := k.pool.Exec(ctx, `UPDATE gateways SET domains_problem = NULLIF($4, ''), domains_due_at = now() + $3::interval
		WHERE cluster_id = $1 AND domains_due_at = $2`, v.cluster, due, next, problem)
	return cmp.Or(err, dbErr)
}

// names is how many domains the cluster has.
func (k *Keeper) names(ctx context.Context, cluster uuid.UUID) (n int, err error) {
	err = k.pool.QueryRow(ctx, `SELECT count(*) FROM domains d JOIN environments e ON e.id = d.environment_id WHERE e.cluster_id = $1`, cluster).Scan(&n)
	return n, err
}

func reasonOf(err error) string {
	if e, ok := errors.AsType[*kube.LoginError](err); ok {
		return e.Reason
	}
	return prose.Sentence(err)
}

// once connects to the cluster, unless the visit has, looks its names up and brings it in step.
func (k *Keeper) once(ctx context.Context, v *visit) (progress, error) {
	// First, as an upgrade stops the API server for a while, which is nothing wrong
	if err := takes(ctx, k.pool, v.cluster); err != nil {
		return progress{}, err
	}
	if v.conn == nil {
		cl, err := k.clusters.Get(ctx, v.cluster)
		if errors.Is(err, clusters.ErrNotFound) {
			return progress{}, errBusy
		}
		if err != nil {
			return progress{}, err
		}
		within, cancel := context.WithTimeout(ctx, connectTimeout)
		defer cancel()
		if v.conn, err = k.connect.Connect(within, cl, kube.Deployer); err != nil {
			return progress{}, err
		}
	}
	looking, err := k.lookUp(ctx, v.cluster)
	if err != nil {
		return progress{}, err
	}
	p, err := k.pass(ctx, v.cluster, v.conn.Dynamic, nil)
	p.looking = looking
	return p, err
}

// lookUp looks up the DNS of the cluster's names that are due, side by side, and records where each leads. It reports whether
// one that's followed doesn't lead to the cluster yet.
func (k *Keeper) lookUp(ctx context.Context, cluster uuid.UUID) (bool, error) {
	rows, _ := k.pool.Query(ctx, `SELECT d.id, d.hostname, d.dns, d.changed_at FROM domains d JOIN environments e ON e.id = d.environment_id WHERE e.cluster_id = $1
		UNION ALL SELECT NULL, base_domain, base_dns, base_changed_at FROM gateways WHERE cluster_id = $1 AND base_domain IS NOT NULL`, cluster)
	type name struct {
		ID       *uuid.UUID
		Hostname string
		DNS      *DNS
		Changed  time.Time
	}
	names, err := pgx.CollectRows(rows, pgx.RowToStructByPos[name])
	if err != nil {
		return false, err
	}
	entries, err := entriesOf(ctx, k.pool, []uuid.UUID{cluster})
	if err != nil {
		return false, err
	}
	var g jobs.Group
	var looking atomic.Bool
	slots := make(chan struct{}, lookupsAtOnce)
	for _, n := range names {
		followed := k.now().Sub(n.Changed) < followFor
		if !k.dueLookup(n.DNS, followed, entries[cluster].addresses()) {
			if followed && n.DNS.Leads != Here {
				looking.Store(true)
			}
			continue
		}
		g.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			var err error
			var found *DNS
			if n.ID != nil {
				found = k.dns.check(ctx, n.Hostname, cluster.String(), entries[cluster])
				// Unless the name's another by now, as its base domain changed
				_, err = k.pool.Exec(ctx, `UPDATE domains SET dns = $3 WHERE id = $1 AND hostname = $2`, n.ID, n.Hostname, found)
			} else {
				// Any name under it: one never asked for before, as others remember what they were told of one that was
				found = k.dns.check(ctx, "velrod-"+uuid.NewString()[:8]+"."+n.Hostname, cluster.String(), entries[cluster])
				_, err = k.pool.Exec(ctx, `UPDATE gateways SET base_dns = $3 WHERE cluster_id = $1 AND base_domain = $2`, cluster, n.Hostname, found)
			}
			if err != nil && ctx.Err() == nil {
				slog.Warn("couldn't record where a domain's DNS leads", "err", err)
			}
			if followed && found.Leads != Here {
				looking.Store(true)
			}
		})
	}
	err = g.Wait()
	return looking.Load(), err
}

// dueLookup is whether to look up a name found as d before, now that its cluster's addresses are those.
func (k *Keeper) dueLookup(d *DNS, followed bool, cluster []netip.Addr) bool {
	if d == nil || d.CheckedAt == nil || !slices.Equal(d.Cluster, cluster) {
		return true
	}
	ago := k.now().Sub(*d.CheckedAt)
	if d.Leads == Here {
		return ago >= dnsRight
	}
	return followed && ago >= dnsSoon || ago >= sometimeAgain-dnsSoon
}

// errBusy means the cluster is being upgraded or rolled back, or takes no public traffic, so its domains wait.
var errBusy = errors.New("the cluster is changing")

// takes returns errBusy while the cluster takes no changes of its domains. In a transaction, it holds changes of the whole
// cluster off until that ends.
func takes(ctx context.Context, q querier, cluster uuid.UUID) error {
	err := scope.Hold(ctx, q, cluster)
	if errors.Is(err, scope.ErrUpgrading) || errors.Is(err, scope.ErrRollingBack) || errors.Is(err, scope.ErrClusterNotFound) {
		return errBusy
	}
	if err != nil {
		return err
	}
	var on bool
	if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateways g WHERE cluster_id = $1 AND revision IS NOT NULL AND EXISTS (
			SELECT 1 FROM gateway_nodes n WHERE n.cluster_id = g.cluster_id AND n.picked))`, cluster).Scan(&on); err != nil {
		return err
	}
	if !on {
		return errBusy
	}
	return nil
}

// Lead has the service's domains lead to port from now on, the first of a release whose replicas answer there, or 0 with
// none, over a connection to their cluster.
func (k *Keeper) Lead(ctx context.Context, cluster, service, environment uuid.UUID, port int, c dynamic.Interface) error {
	lead := func(q querier) error {
		_, err := q.Exec(ctx, `UPDATE service_settings SET main_port = NULLIF($3, 0) WHERE service_id = $1 AND environment_id = $2`, service, environment, port)
		return err
	}
	var moves bool
	if err := k.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM domains d JOIN service_settings st USING (service_id, environment_id)
		WHERE service_id = $1 AND environment_id = $2 AND st.main_port IS DISTINCT FROM NULLIF($3, 0))`, service, environment, port).Scan(&moves); err != nil {
		return err
	}
	err := errBusy
	if moves {
		// Recorded only once the cluster has it, so a try that fails is made again
		_, err = k.pass(ctx, cluster, c, lead)
	}
	if errors.Is(err, errBusy) {
		err = lead(k.pool)
	}
	return cmp.Or(err, Soon(ctx, k.pool, cluster))
}

// progress is what a pass leaves for the next: whether it changed something, whether something's on its way, of a domain
// that's followed or of any other, and whether a followed one's DNS is looked for.
type progress struct{ changed, followed, waiting, looking bool }

// pass brings the cluster in step with its domains once, and reads how each is there. Passes over a cluster take turns, each
// going by what's asked for as its own begins, once first has recorded what's to change with it, if given.
func (k *Keeper) pass(ctx context.Context, cluster uuid.UUID, c dynamic.Interface, first func(querier) error) (p progress, err error) {
	ctx, cancel := context.WithTimeout(ctx, passTimeout)
	defer cancel()
	err = pgx.BeginFunc(ctx, k.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('domains:' || $1::text, 0))`, cluster); err != nil {
			return err
		}
		if err := takes(ctx, tx, cluster); err != nil {
			return err
		}
		if first != nil {
			if err := first(tx); err != nil {
				return err
			}
		}
		list, err := wantedIn(ctx, tx, cluster)
		if err != nil {
			return err
		}
		states, changed, err := step(ctx, c, cluster, list)
		if err != nil {
			return err
		}
		p.changed = changed
		for _, w := range list {
			st := states[w.id]
			if w.certify && !st.Failed && st.Refused == "" && (!st.Certified || w.port != 0 && !st.Routed) {
				p.waiting, p.followed = true, p.followed || k.now().Sub(w.changed) < followFor
			}
			// Unless someone changed it since, which the next reads it anew for
			if _, err := tx.Exec(ctx, `UPDATE domains SET state = $2 WHERE id = $1 AND changed_at = $3 AND state IS DISTINCT FROM $2`, w.id, st, w.changed); err != nil {
				return err
			}
		}
		return nil
	})
	return p, err
}

// wantedIn are the cluster's domains as it should have them. Those of a service that's being deleted go with it.
func wantedIn(ctx context.Context, tx pgx.Tx, cluster uuid.UUID) ([]wanted, error) {
	rows, _ := tx.Query(ctx, `SELECT d.id, e.project_id, e.id, d.hostname, d.certificate, e.namespace, s.hostname,
			CASE WHEN st.main_port IS NOT NULL THEN coalesce(d.port, st.main_port) ELSE 0 END, s.id,
			d.state IS NOT NULL AND (d.state ->> 'certified')::boolean OR d.certificate = 'private' OR coalesce(d.dns ->> 'leads', 'nowhere') <> 'nowhere', d.changed_at
		FROM domains d JOIN services s ON s.id = d.service_id JOIN projects p ON p.id = s.project_id
			JOIN service_settings st ON st.service_id = d.service_id AND st.environment_id = d.environment_id
			JOIN environments e ON e.id = d.environment_id
		WHERE e.cluster_id = $1 AND NOT s.deleting AND NOT p.deleting ORDER BY d.hostname`, cluster)
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (wanted, error) {
		var w wanted
		err := row.Scan(&w.id, &w.project, &w.environment, &w.hostname, &w.certificate, &w.namespace, &w.service, &w.port, &w.selector, &w.certify, &w.changed)
		return w, err
	})
}

// step applies what of the domains' objects the cluster doesn't have as they should be, deletes those of domains that are
// gone, and reads how each domain is. What it refuses of one domain keeps no other from being brought in step.
func step(ctx context.Context, c dynamic.Interface, cluster uuid.UUID, list []wanted) (states map[uuid.UUID]*State, changed bool, err error) {
	have, err := existing(ctx, c)
	if err != nil {
		return nil, false, err
	}
	want, refused := map[key]*unstructured.Unstructured{}, map[string]string{}
	for i := range list {
		w := &list[i]
		// Asked for once, it's kept, whatever DNS says for a moment
		w.certify = w.certify || have[key{certificates, gateway.Namespace, w.hostname}] != nil
		maps.Copy(want, render(*w, cluster))
	}
	for _, id := range slices.SortedFunc(maps.Keys(want), byOrder) {
		o := want[id]
		if had, there := have[id]; there && had.GetAnnotations()[hashAnnotation] == o.GetAnnotations()[hashAnnotation] || refused[id.name] != "" {
			continue
		}
		_, err := c.Resource(id.kind).Namespace(id.namespace).Apply(ctx, id.name, o, metav1.ApplyOptions{FieldManager: "velrod", Force: true})
		if status, ok := errors.AsType[*k8serrors.StatusError](err); ok && !passing(status) {
			refused[id.name] = fmt.Sprintf("Kubernetes refused its %s: %s", kinds[id.kind], prose.EndSentence(status.ErrStatus.Message))
			continue
		}
		if err != nil {
			return nil, false, err
		}
		changed = true
	}
	gone := slices.SortedFunc(maps.Keys(have), byOrder)
	for _, id := range slices.DeleteFunc(gone, func(id key) bool { return want[id] != nil }) {
		if err := deleted(c.Resource(id.kind).Namespace(id.namespace).Delete(ctx, id.name, metav1.DeleteOptions{})); err != nil {
			return nil, false, err
		}
		// cert-manager leaves a certificate's key
		if id.kind == certificates {
			if err := deleted(c.Resource(secrets).Namespace(id.namespace).Delete(ctx, id.name, metav1.DeleteOptions{})); err != nil {
				return nil, false, err
			}
		}
		changed = true
	}
	states, err = statesOf(ctx, c, list, have)
	for _, w := range list {
		if why := refused[w.hostname]; why != "" && err == nil {
			states[w.id].Refused = why
		}
	}
	return states, changed, err
}

// passing is whether an error is the API server's for now, which says nothing of what was asked of it.
func passing(err *k8serrors.StatusError) bool {
	return k8serrors.IsServerTimeout(err) || k8serrors.IsTimeout(err) || k8serrors.IsTooManyRequests(err) || k8serrors.IsServiceUnavailable(err) ||
		k8serrors.IsInternalError(err) || k8serrors.IsUnauthorized(err)
}

func deleted(err error) error {
	if k8serrors.IsNotFound(err) {
		return nil
	}
	return err
}

// existing are the domains' objects the cluster has, whichever domain they're of.
func existing(ctx context.Context, c dynamic.Interface) (map[key]*unstructured.Unstructured, error) {
	have := map[key]*unstructured.Unstructured{}
	for _, in := range []struct {
		kind      schema.GroupVersionResource
		namespace string
	}{{certificates, gateway.Namespace}, {listenerSets, gateway.Namespace}, {httpRoutes, metav1.NamespaceAll}, {policies, metav1.NamespaceAll}} {
		found, err := c.Resource(in.kind).Namespace(in.namespace).List(ctx, metav1.ListOptions{LabelSelector: gateway.DomainLabel})
		if err != nil {
			return nil, fmt.Errorf("list %s: %w", in.kind.Resource, err)
		}
		for i := range found.Items {
			o := &found.Items[i]
			have[key{in.kind, o.GetNamespace(), o.GetName()}] = o
		}
	}
	return have, nil
}

// statesOf reads how each domain is from its objects, as the cluster had them.
func statesOf(ctx context.Context, c dynamic.Interface, list []wanted, have map[key]*unstructured.Unstructured) (map[uuid.UUID]*State, error) {
	states, waiting := map[uuid.UUID]*State{}, false
	for _, w := range list {
		st := &State{}
		states[w.id] = st
		at := func(kind schema.GroupVersionResource, namespace string) any {
			if o := have[key{kind, namespace, w.hostname}]; o != nil && o.GetLabels()[gateway.DomainLabel] == w.id.String() {
				return o.Object
			}
			return nil
		}
		certificate := field(at(certificates, gateway.Namespace), "status")
		// One that's being renewed still has the last, which a Certificate says as it's Ready
		ready, _, _, _ := condition(field(certificate, "conditions"), "Ready")
		issuing, reason, why, _ := condition(field(certificate, "conditions"), "Issuing")
		st.Certified = ready == "True"
		if t, err := time.Parse(time.RFC3339, text(certificate, "notAfter")); err == nil {
			st.ExpiresAt = &t
		}
		if !st.Certified {
			waiting = true
			if issuing == "False" && reason == "Failed" {
				st.Failed, st.Issuing = true, issuanceFailed(why)
			}
		}
		listener := field(at(listenerSets, gateway.Namespace), "status", "listeners")
		programmed, _, why, _ := condition(field(listener, "conditions"), "Programmed")
		if conflicted, _, _, _ := condition(field(listener, "conditions"), "Conflicted"); conflicted == "True" {
			st.Refused = "Something else in the cluster listens for it: " + prose.EndSentence(why)
		}
		route := field(at(httpRoutes, w.namespace), "status", "parents")
		accepted, _, notAccepted, said := condition(field(route, "conditions"), "Accepted")
		resolved, _, notResolved, _ := condition(field(route, "conditions"), "ResolvedRefs")
		st.Routed = programmed == "True" && accepted == "True" && resolved == "True"
		if st.Certified && programmed == "True" && said && !st.Routed && st.Refused == "" {
			if accepted == "True" {
				notAccepted = notResolved
			}
			st.Refused = "The cluster doesn't take its route: " + prose.EndSentence(notAccepted)
		}
	}
	if !waiting {
		return states, nil
	}
	found, err := c.Resource(challenges).Namespace(gateway.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list challenges: %w", err)
	}
	for _, w := range list {
		for _, o := range found.Items {
			if st := states[w.id]; !st.Certified && !st.Failed && text(o.Object, "spec", "dnsName") == w.hostname {
				st.Issuing = challengeWaits(text(o.Object, "status", "reason"))
			}
		}
	}
	return states, nil
}

// issuanceFailed is why cert-manager got no certificate, without how it says so.
func issuanceFailed(why string) string {
	for _, before := range []string{" state: ", "to become ready: ", "will be retried: "} {
		if _, after, ok := strings.Cut(why, before); ok {
			return after
		}
	}
	return why
}

// challengeWaits says what Let's Encrypt's check waits for, from why cert-manager says it does: it asks for the check only
// once what Let's Encrypt will ask for answers from inside the cluster.
func challengeWaits(reason string) string {
	switch {
	case strings.Contains(reason, "no such host"):
		return "The cluster doesn't find its DNS record yet. That can take a while after the record is added."
	case strings.Contains(reason, "wrong status code"), strings.Contains(reason, "did not get expected response"):
		return "Something other than the cluster still answers requests for it on port 80."
	case strings.Contains(reason, "failed to perform self check"):
		return "Requests for it on port 80 don't get to the cluster yet, which Let's Encrypt's check needs."
	}
	return "Let's Encrypt checks that it leads to the cluster."
}
