package setup

import (
	"context"
	"encoding/json"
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
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/rollback"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

// GatewayWorker works the gateway's runs: it checks the nodes public traffic comes in through, side by side, then puts
// what it needs in the cluster from the control plane.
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
	before, err := w.store.addOns(ctx, c.ID)
	if err != nil {
		return j.retryOrFail(ctx, err)
	}
	sr.log(uuid.Nil, runlog.Info, fmt.Sprintf("Bringing public traffic into %s.", c.Name))
	g := &gatewayRun{store: w.store, before: map[string]Change{}, reach: w.reach}
	for _, change := range before {
		g.before[change.Name] = change
	}
	sr.stage = g.runStage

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
		failure = fmt.Sprintf("Velrod couldn't bring public traffic in: a stage failed on %s.", prose.JoinAnd(failed))
		sr.log(uuid.Nil, runlog.Error, failure)
	} else {
		if err := w.store.gatewayInstalled(ctx, c.ID); err != nil {
			return j.retryOrFail(ctx, err)
		}
		sr.log(uuid.Nil, runlog.Success, fmt.Sprintf("Finished: %s takes public traffic.", c.Name))
	}
	if err := j.finish(ctx, failure); err != nil {
		return j.retryOrFail(ctx, err)
	}
	slog.Info("brought public traffic in", "cluster", c.Name, "run", j.runID, "failed", len(failed))
	return nil
}

// gatewayInstalled records that a run put what this Velrod would in the cluster.
func (s *Store) gatewayInstalled(ctx context.Context, clusterID uuid.UUID) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateways SET revision = $2 WHERE cluster_id = $1 AND wanted`, clusterID, gateway.Revision)
	return err
}

// addOns are what the gateway's runs put in the cluster, or a rollback took out of it that a restore may have brought
// back, one change for each thing with every object any of them recorded, in the order they went in.
func (s *Store) addOns(ctx context.Context, clusterID uuid.UUID) ([]Change, error) {
	var removed []Change
	err := s.pool.QueryRow(ctx, `SELECT removed FROM gateways WHERE cluster_id = $1`, clusterID).Scan(&removed)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	rows, _ := s.pool.Query(ctx, `SELECT st.changes FROM setup_stages st JOIN setup_runs r ON r.id = st.run_id
		WHERE r.cluster_id = $1 AND r.kind = 'gateway' ORDER BY r.created_at, r.id, st.position`, clusterID)
	recorded, err := pgx.CollectRows(rows, pgx.RowTo[[]Change])
	if err != nil {
		return nil, err
	}
	var out []Change
	for _, c := range slices.Concat(append([][]Change{removed}, recorded...)...) {
		if c.Kind != ChangeAddOn {
			continue
		}
		i := slices.IndexFunc(out, func(o Change) bool { return o.Name == c.Name })
		if i == -1 {
			out = append(out, c)
			continue
		}
		out[i].Value = c.Value
		out[i].Objects = append(out[i].Objects, without(c.Objects, out[i].Objects)...)
	}
	return out, nil
}

// closeGateway works a rollback of the gateway: it takes public traffic out of the cluster, and with it what Velrod put
// there for it.
func (w *RollbackWorker) closeGateway(ctx context.Context, job *river.Job[RollbackArgs], r rollback.Rollback, c clusters.Cluster, signer ssh.Signer,
	known ssh.PublicKey, log runlog.Logger) error {
	log(uuid.Nil, runlog.Info, fmt.Sprintf("Taking public traffic out of %s, with what Velrod put there for it.", c.Name))
	failure, err := w.removeAddOns(ctx, c, signer, known, log)
	if err := firstErr(ctx.Err(), err); err != nil {
		return w.retryOrFail(ctx, job, err)
	}
	if failure != "" {
		log(uuid.Nil, runlog.Error, failure)
	} else {
		log(uuid.Nil, runlog.Success, fmt.Sprintf("Finished: no public traffic comes into %s any more.", c.Name))
	}
	if err := w.store.finishRollback(ctx, job, r, failure); err != nil {
		return w.retryOrFail(ctx, job, err)
	}
	slog.Info("took public traffic out", "cluster", c.Name, "rollback", r.ID, "failed", failure != "")
	return nil
}

// closeConnected takes public traffic out of a connected cluster that Velrod is about to leave, if it comes in.
func (w *RollbackWorker) closeConnected(ctx context.Context, c clusters.Cluster, signer ssh.Signer, known ssh.PublicKey, log runlog.Logger) (string, error) {
	var on bool
	if err := w.store.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateways WHERE cluster_id = $1 AND wanted)`, c.ID).Scan(&on); err != nil || !on {
		return "", err
	}
	log(uuid.Nil, runlog.Info, fmt.Sprintf("Taking public traffic out of %s first, with what Velrod put there for it.", c.Name))
	return w.removeAddOns(ctx, c, signer, known, log)
}

// addOnUse says what else in the cluster uses an add-on's types, as namespace/name lines, which deleting them would
// delete too: whatever isn't in Velrod's namespace or a project's.
var addOnUse = map[string]string{
	gateway.GatewayAPI.Name:   "gateways,httproutes,grpcroutes,tlsroutes,tcproutes,udproutes,listenersets",
	gateway.CertManager.Name:  "certificates,certificaterequests,issuers,clusterissuers",
	gateway.EnvoyGateway.Name: "envoyproxies,backendtrafficpolicies,clienttrafficpolicies,securitypolicies,envoyextensionpolicies,envoypatchpolicies,backends,httproutefilters",
}

// removeAddOns deletes what Velrod put in the cluster for public traffic, the last first, but for what something else
// there uses by now. It returns why it failed, if it did, and an error only when it couldn't read or record it.
func (w *RollbackWorker) removeAddOns(ctx context.Context, c clusters.Cluster, signer ssh.Signer, known ssh.PublicKey, log runlog.Logger) (string, error) {
	addOns, err := w.store.addOns(ctx, c.ID)
	if err != nil {
		return "", err
	}
	cp := c.Nodes[0]
	cpLog := func(level runlog.Level, message string) { log(cp.ID, level, message) }
	failed := func(err error) (string, error) {
		cpLog(runlog.Error, prose.Sentence(err))
		return fmt.Sprintf("Velrod couldn't take everything out of %s. Turn it off again to carry on.", c.Name), nil
	}
	target := targetOf(cp)
	cpLog(runlog.Info, fmt.Sprintf("Connecting to %s, the control plane, on port %d as %s.", target.Address, target.Port, target.User))
	conn, err := connect(ctx, w.dial, target, signer, known, cpLog)
	if err != nil {
		return failed(err)
	}
	defer conn.close()
	have, err := conn.readGateway(ctx)
	if err != nil {
		return failed(err)
	}
	there := map[string]gateway.Part{gateway.GatewayAPI.Name: have.GatewayAPI, gateway.CertManager.Name: have.CertManager, gateway.EnvoyGateway.Name: have.EnvoyGateway}

	// Its namespace stays while anything Velrod put there does
	var kept []string
	for _, a := range slices.Backward(addOns) {
		// Someone may have put their own there since, whose objects have the same names
		if there[a.Name].Theirs() {
			cpLog(runlog.Info, fmt.Sprintf("The cluster's %s was put there by someone else, so it stays.", a.Name))
			continue
		}
		if types := addOnUse[a.Name]; types != "" && there[a.Name].There {
			users, err := conn.othersUsing(ctx, types)
			if err != nil {
				return failed(err)
			}
			if len(users) > 0 {
				kept = append(kept, a.Name)
				cpLog(runlog.Warning, fmt.Sprintf("%s stays, as something else in the cluster uses it by now: %s.", a.Name, prose.JoinAnd(users)))
				continue
			}
		}
		// The Gateway API is only types, which no namespace holds
		in := slices.DeleteFunc(slices.Clone(kept), func(name string) bool { return name == gateway.GatewayAPI.Name })
		if a.Objects[0] == "namespace/"+gateway.Namespace && len(in) > 0 {
			cpLog(runlog.Info, fmt.Sprintf("The namespace %s stays with %s.", gateway.Namespace, prose.JoinAnd(in)))
			kept = append(kept, a.Name)
			continue
		}
		cpLog(runlog.Info, fmt.Sprintf("Deleting %s.", strings.TrimSpace(a.Name+" "+a.Value)))
		if a.Objects[0] == "namespace/"+gateway.Namespace {
			if err := conn.deleteNamespace(ctx); err != nil {
				return failed(err)
			}
			continue
		}
		if err := conn.change(ctx, kubectlVelrod+" delete --ignore-not-found --timeout=3m "+quoteAll(a.Objects), ""); err != nil {
			// Its types went with an earlier try, and what was of them too
			if _, known, _ := conn.read(ctx, kubectlVelrod+" get --ignore-not-found "+quoteAll(a.Objects)); known {
				return failed(err)
			}
		}
	}
	if err := conn.change(ctx, kubectlVelrod+" label node -l "+gateway.NodeLabel+" "+gateway.NodeLabel+"-", ""); err != nil {
		return failed(err)
	}
	list, err := json.Marshal(slices.DeleteFunc(addOns, func(a Change) bool { return slices.Contains(kept, a.Name) }))
	if err != nil {
		return "", err
	}
	_, err = w.store.pool.Exec(ctx, `UPDATE gateways SET removed = $2 WHERE cluster_id = $1`, c.ID, list)
	return "", err
}

// deleteNamespace deletes Velrod's namespace, last, and waits a while for it to go. A Pod on a node that's out of reach
// holds it until the node is back, which leaves nothing for Velrod to do.
func (n *node) deleteNamespace(ctx context.Context) error {
	if err := n.change(ctx, kubectlVelrod+" delete --ignore-not-found --wait=false namespace/"+gateway.Namespace, ""); err != nil {
		return err
	}
	err := waitFor(ctx, namespaceTimeout, func() (string, error) {
		out, ok, err := n.read(ctx, kubectlVelrod+" get --ignore-not-found namespace/"+gateway.Namespace+" -o name")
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

// othersUsing names a few objects of the types that neither Velrod's namespace nor a project's holds, none for types the
// cluster doesn't have.
func (n *node) othersUsing(ctx context.Context, types string) ([]string, error) {
	out, ok, err := n.read(ctx, `ours=" `+gateway.Namespace+` $(`+kubectlVelrod+` get namespaces -l app.kubernetes.io/managed-by=velrod -o 'jsonpath={.items[*].metadata.name}') "
for t in $(tr , ' ' <<<'`+types+`'); do
  # A type the cluster doesn't have has no objects
  `+kubectlVelrod+` get "$t" -A -o 'jsonpath={range .items[*]}{.metadata.namespace}{"\t"}{.kind}{"\t"}{.metadata.name}{"\n"}{end}' 2>/dev/null || true
done | while IFS=$'\t' read -r namespace kind name; do
  case "$ours" in *" $namespace "*) ;; *) printf '%s %s/%s\n' "$kind" "$namespace" "$name" ;; esac
done | head -n 5`)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("couldn't tell whether anything else in the cluster uses it")
	}
	var users []string
	for line := range strings.SplitSeq(out, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			users = append(users, "the "+strings.Replace(line, " /", " ", 1))
		}
	}
	return users, nil
}
