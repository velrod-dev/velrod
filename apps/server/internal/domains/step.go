package domains

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"

	"github.com/velrod-dev/velrod/apps/server/internal/gateway"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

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

// progress is what a pass leaves for the next: whether it changed something, and when someone last changed a domain that's on
// its way, zero with none.
type progress struct {
	changed bool
	waiting time.Time
}

// handover is a service's visitors going to another port of it.
type handover struct {
	service Service
	port    int
}

// refused is a *RefusedError when a route visitors come by already couldn't be moved. One that isn't there yet can't lose
// any, nor one that leads there as it is.
func (h handover) refused(list []wanted, have objects, refused map[key]string) error {
	for _, w := range list {
		route := key{httpRoutes, w.namespace, w.hostname}
		if why := refused[route]; w.selector == h.service.ID && why != "" && have[route] != nil && !holds(have[route].Object["spec"], render(w, h.service.Cluster)[route].Object["spec"]) {
			return &RefusedError{Hostname: w.hostname, Reason: why}
		}
	}
	return nil
}

// pass brings the cluster in step with its domains once, and reads how each is there. Passes over a cluster take turns, each
// going by what's asked for as its own begins, and the handover it makes, if any, which counts only once the cluster has it.
func (k *Keeper) pass(ctx context.Context, cluster uuid.UUID, c dynamic.Interface, to *handover) (p progress, err error) {
	ctx, cancel := context.WithTimeout(ctx, passTimeout)
	defer cancel()
	err = pgx.BeginFunc(ctx, k.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('domains:' || $1::text, 0))`, cluster); err != nil {
			return err
		}
		if err := takes(ctx, tx, cluster); err != nil {
			return err
		}
		if to != nil {
			if err := lead(ctx, tx, to.service, to.port); err != nil {
				return err
			}
		}
		have, err := existing(ctx, c)
		if err != nil {
			return err
		}
		list, err := wantedIn(ctx, tx, cluster, have)
		if err != nil {
			return err
		}
		var refused map[key]string
		if refused, p.changed, err = step(ctx, c, cluster, list, have); err != nil {
			return err
		}
		if to != nil {
			if err := to.refused(list, have, refused); err != nil {
				return err
			}
		}
		states, err := statesOf(ctx, c, list, have, refused)
		if err != nil {
			return err
		}
		for i, w := range list {
			st := states[i]
			if w.certify && !st.Failed && st.Refused == "" && (!st.Certified || w.port != 0 && !st.Routed) && w.changed.After(p.waiting) {
				p.waiting = w.changed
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

// wantedIn are the cluster's domains as it should have them. Those of a service that's being deleted go with it. A
// certificate is asked for once DNS leads somewhere, and kept from then on, whatever DNS says for a moment.
func wantedIn(ctx context.Context, tx pgx.Tx, cluster uuid.UUID, have objects) ([]wanted, error) {
	rows, _ := tx.Query(ctx, `SELECT d.id, e.project_id, e.id, d.hostname, d.certificate, e.namespace, s.hostname,
			CASE WHEN st.main_port IS NOT NULL THEN coalesce(d.port, st.main_port) ELSE 0 END, s.id,
			d.certificate = 'private' OR coalesce(d.dns ->> 'leads', 'nowhere') <> 'nowhere', d.changed_at
		FROM domains d JOIN services s ON s.id = d.service_id JOIN projects p ON p.id = s.project_id
			JOIN service_settings st ON st.service_id = d.service_id AND st.environment_id = d.environment_id
			JOIN environments e ON e.id = d.environment_id
		WHERE e.cluster_id = $1 AND NOT s.deleting AND NOT p.deleting ORDER BY d.hostname`, cluster)
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (wanted, error) {
		var w wanted
		err := row.Scan(&w.id, &w.project, &w.environment, &w.hostname, &w.certificate, &w.namespace, &w.service, &w.port, &w.selector, &w.certify, &w.changed)
		w.certify = w.certify || have[key{certificates, gateway.Namespace, w.hostname}] != nil
		return w, err
	})
}

// step applies what of the domains' objects the cluster doesn't have as they should be, and deletes those of domains that
// are gone. What the cluster refuses of a domain, and what builds on that, is returned with why, and keeps no other from
// being brought in step.
func step(ctx context.Context, c dynamic.Interface, cluster uuid.UUID, list []wanted, have objects) (refused map[key]string, changed bool, err error) {
	want, refused := objects{}, map[key]string{}
	// By hostname
	why := map[string]string{}
	for _, w := range list {
		maps.Copy(want, render(w, cluster))
	}
	for _, id := range slices.SortedFunc(maps.Keys(want), byOrder) {
		o := want[id]
		if current(o, have[id]) {
			continue
		}
		if why[id.name] != "" {
			refused[id] = why[id.name]
			continue
		}
		_, err := c.Resource(id.kind.GroupVersionResource).Namespace(id.namespace).Apply(ctx, id.name, o, metav1.ApplyOptions{FieldManager: "velrod", Force: true})
		if status, ok := errors.AsType[*k8serrors.StatusError](err); ok && !passing(status) {
			why[id.name] = fmt.Sprintf("Kubernetes refused its %s: %s", id.kind.name, prose.EndSentence(status.ErrStatus.Message))
			refused[id] = why[id.name]
			continue
		}
		if err != nil {
			return nil, false, err
		}
		changed = true
	}
	gone := slices.DeleteFunc(slices.SortedFunc(maps.Keys(have), byOrder), func(id key) bool { return want[id] != nil })
	for i, id := range gone {
		// cert-manager leaves a certificate's key. It goes once the certificate has, and before the last of the domain's
		// objects, for which a try that fails is made again
		last := i+1 == len(gone) || gone[i+1].name != id.name
		if last && want[key{certificates, gateway.Namespace, id.name}] == nil {
			if err := deleted(c.Resource(secrets).Namespace(gateway.Namespace).Delete(ctx, id.name, metav1.DeleteOptions{})); err != nil {
				return nil, false, err
			}
		}
		if err := deleted(c.Resource(id.kind.GroupVersionResource).Namespace(id.namespace).Delete(ctx, id.name, metav1.DeleteOptions{})); err != nil {
			return nil, false, err
		}
		changed = true
	}
	return refused, changed, nil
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
func existing(ctx context.Context, c dynamic.Interface) (objects, error) {
	have := objects{}
	for _, k := range kinds {
		found, err := c.Resource(k.GroupVersionResource).Namespace(k.namespace).List(ctx, metav1.ListOptions{LabelSelector: gateway.DomainLabel})
		if err != nil {
			return nil, fmt.Errorf("list %s: %w", k.Resource, err)
		}
		for i := range found.Items {
			o := &found.Items[i]
			have[key{k, o.GetNamespace(), o.GetName()}] = o
		}
	}
	return have, nil
}
