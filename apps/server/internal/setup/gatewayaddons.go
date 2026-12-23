package setup

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/gateway"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

// namespaceTimeout is how long Velrod waits for its namespace to go; tests shorten it
var namespaceTimeout = time.Minute

// addOn is something Velrod put in a cluster for public traffic: the version it put there last, and the objects every
// version it put there had, as kubectl names them, such as deployment.apps/cert-manager. Those a later one dropped
// stay, as a restore may bring them back.
type addOn struct {
	Name    string   `json:"name"`
	Version string   `json:"version"`
	Objects []string `json:"objects"`
}

// addOns are a cluster's, in the order they first went in.
type addOns []addOn

// put records that the release is there, with its objects, and returns what was there of it before.
func (a *addOns) put(release gateway.Release, objects []string) (before addOn) {
	i := slices.IndexFunc(*a, func(o addOn) bool { return o.Name == release.Name })
	if i == -1 {
		*a = append(*a, addOn{Name: release.Name, Version: release.Version, Objects: objects})
		return addOn{}
	}
	before = (*a)[i]
	(*a)[i].Version, (*a)[i].Objects = release.Version, slices.Concat(before.Objects, without(objects, before.Objects))
	return before
}

// addOns are what Velrod has put in the cluster for public traffic, whether or not it's deleted since.
func (s *Store) addOns(ctx context.Context, clusterID uuid.UUID) (addOns, error) {
	var list addOns
	err := s.pool.QueryRow(ctx, `SELECT add_ons FROM gateways WHERE cluster_id = $1`, clusterID).Scan(&list)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return list, err
}

func (s *Store) recordAddOns(ctx context.Context, clusterID uuid.UUID, list addOns) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateways SET add_ons = $2 WHERE cluster_id = $1`, clusterID, list)
	return err
}

// recordAuthority records the certificate of the cluster's own authority, in PEM.
func (s *Store) recordAuthority(ctx context.Context, clusterID uuid.UUID, certificate string) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateways SET authority = $2 WHERE cluster_id = $1`, clusterID, certificate)
	return err
}

// removeAddOns takes public traffic out of the cluster: it deletes what Velrod put there for it, the last first, but for
// what something else there uses by now, and what someone else has put there since under the same names.
func (s *stageChanges) removeAddOns(ctx context.Context, list addOns) error {
	have, err := s.readGateway(ctx)
	if err != nil {
		return err
	}
	// First its domains, whose objects are in projects' namespaces too, and may outlive what they're of
	if err := s.change(ctx, kube.Prelude+gateway.RemoveDomainsScript, ""); err != nil {
		return err
	}
	// What stays in Velrod's namespace, which it can't go without
	var staying []string
	for _, a := range slices.Backward(list) {
		there := have.Parts[a.Name]
		if there.Theirs() {
			s.log(runlog.Info, fmt.Sprintf("The cluster's %s was put there by someone else, so it stays.", a.Name))
			continue
		}
		if there.There {
			out, ok, err := s.read(ctx, kube.Prelude+gateway.UsersScript(a.Name))
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("couldn't tell whether anything else in the cluster uses %s", a.Name)
			}
			if users := gateway.ParseUsers(out); len(users) > 0 {
				s.log(runlog.Warning, fmt.Sprintf("%s stays, as something else in the cluster uses it by now: %s.", a.Name, prose.JoinAnd(users)))
				// The Gateway API is only types, which no namespace holds
				if a.Name != gateway.GatewayAPI.Name {
					staying = append(staying, a.Name)
				}
				continue
			}
		}
		if err := s.change(ctx, kubectlVelrod+" delete --ignore-not-found --timeout=3m "+quoteAll(a.Objects), ""); err != nil {
			// Its types went with an earlier try, and what was of them too
			if _, known, _ := s.read(ctx, kubectlVelrod+" get --ignore-not-found "+quoteAll(a.Objects)); known {
				return err
			}
		}
		s.changes = append(s.changes, Change{Kind: ChangeAddOnRemoved, Name: a.Name, Value: a.Version})
	}
	if err := s.change(ctx, kubectlVelrod+" label node -l "+gateway.NodeLabel+" "+gateway.NodeLabel+"-", ""); err != nil {
		return err
	}
	if len(staying) > 0 {
		s.log(runlog.Info, fmt.Sprintf("The namespace %s stays with %s.", gateway.Namespace, prose.JoinAnd(staying)))
		return nil
	}
	return s.deleteNamespace(ctx)
}

// deleteNamespace deletes Velrod's namespace, last, and waits a while for it to go. A Pod on a node that's out of reach
// holds it until the node is back, which leaves nothing for Velrod to do.
func (n *node) deleteNamespace(ctx context.Context) error {
	// One without Velrod's label is someone else's
	if err := n.change(ctx, kubectlVelrod+" delete namespace -l "+gateway.AddOnLabel+"=gateway --wait=false", ""); err != nil {
		return err
	}
	err := waitFor(ctx, namespaceTimeout, func() (string, error) {
		out, ok, err := n.read(ctx, kubectlVelrod+" get namespace -l "+gateway.AddOnLabel+"=gateway -o name")
		if err != nil || ok && strings.TrimSpace(out) == "" {
			return "", err
		}
		return "it's still there", nil
	})
	if err == nil || ctx.Err() != nil {
		return ctx.Err()
	}
	out, _, err := n.read(ctx, kubectlVelrod+` get pods -o 'jsonpath={range .items[*]}{.spec.nodeName}{"\n"}{end}' | sort -u`)
	if err != nil {
		return err
	}
	where := "something in it"
	if on := strings.Fields(out); len(on) > 0 {
		where = "Pods on " + prose.JoinAnd(on)
	}
	n.log(runlog.Warning, fmt.Sprintf("The namespace %s is being deleted, and waits for %s, which Kubernetes finishes once it can. Until then, public traffic can't be brought in again.", gateway.Namespace, where))
	return nil
}

// removalTimeout bounds taking public traffic out before the nodes' own rollbacks: a delete's time for each add-on, and
// the namespace's
const removalTimeout = 15 * time.Minute

// closeGateway takes public traffic out of a connected cluster that Velrod is about to leave, if any of it is there, and
// drops its records. It returns why it couldn't, and an error only when it couldn't read or record it.
func (w *RollbackWorker) closeGateway(ctx context.Context, c clusters.Cluster, signer ssh.Signer, known map[uuid.UUID]ssh.PublicKey, log runlog.Logger) (string, error) {
	var there bool
	if err := w.store.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateways WHERE cluster_id = $1 AND there)`, c.ID).Scan(&there); err != nil || !there {
		return "", err
	}
	list, err := w.store.addOns(ctx, c.ID)
	if err != nil {
		return "", err
	}
	cp := c.Nodes[0]
	cpLog := func(level runlog.Level, message string) { log(cp.ID, level, message) }
	cpLog(runlog.Info, fmt.Sprintf("Taking public traffic out of %s first, with what Velrod put there for it.", c.Name))
	removal, cancel := context.WithTimeout(ctx, removalTimeout)
	defer cancel()
	conn, err := connect(removal, w.dial, targetOf(cp), signer, known[cp.ID], cpLog)
	if err == nil {
		defer conn.close()
		err = (&stageChanges{node: conn}).removeAddOns(removal, list)
	}
	if err != nil {
		cpLog(runlog.Error, prose.Sentence(err))
		return fmt.Sprintf("Velrod couldn't take public traffic out of %s. Delete it again to carry on.", c.Name), nil
	}
	_, err = w.store.pool.Exec(ctx, `DELETE FROM gateways WHERE cluster_id = $1`, c.ID)
	return "", err
}
