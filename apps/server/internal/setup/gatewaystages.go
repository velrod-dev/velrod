package setup

import (
	"cmp"
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/domains"
	"github.com/velrod-dev/velrod/apps/server/internal/gateway"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

// kubectlVelrod is kubectl in Velrod's namespace, with a request's time for what the API server takes longer over, and
// applyVelrod applies files with it as kube.Apply does
const (
	kubectlVelrod = "kubectl --kubeconfig " + adminConf + " --cache-dir /dev/null --request-timeout 60s -n " + gateway.Namespace
	applyVelrod   = kubectlVelrod + " apply --server-side --field-manager velrod --force-conflicts"
)

// Tests shorten these
var (
	// addOnTimeout is how long each of the gateway's workloads has to be ready, which takes pulling its images
	addOnTimeout = 10 * time.Minute
	// answerTimeout is how long the gateway has to answer at a node's address once its Envoy is ready
	answerTimeout = 2 * time.Minute
)

// gatewayRun is one run that changes how public traffic comes into a cluster, as its stages see it.
type gatewayRun struct {
	store *Store
	// addOns is what Velrod has put in the cluster by now, as recorded
	addOns addOns
	// reach requests a node's address from where Velrod runs
	reach func(ctx context.Context, address netip.Addr) error
}

func (g *gatewayRun) runStage(ctx context.Context, r stageRun, stage string) ([]Change, error) {
	s := &stageChanges{node: r.conn, suffix: ".velrod-" + r.runID.String()[:8]}
	var err error
	switch stage {
	case StagePorts:
		err = g.readPorts(ctx, r)
	case StageGatewayAPI:
		err = g.installGatewayAPI(ctx, s, r)
	case StageCertManager:
		err = g.installCertManager(ctx, s, r)
	case StageEnvoyGateway:
		err = g.installEnvoyGateway(ctx, s, r)
	case StageGateway:
		err = g.openGateway(ctx, s, r)
	case StageGatewayRemoval:
		err = s.removeAddOns(ctx, g.addOns)
	default:
		err = fmt.Errorf("unknown stage %q", stage)
	}
	return s.changes, err
}

// readPorts makes sure nothing on the node answers at the ports public traffic comes in at, and records the addresses
// it comes in at there.
func (g *gatewayRun) readPorts(ctx context.Context, r stageRun) error {
	have, err := r.conn.readGatewayNode(ctx, r.cluster)
	if err != nil {
		return err
	}
	// The cluster's own Services and Pods were read as the run was asked for
	if problem := have.Problem(); problem != "" {
		return errors.New(problem)
	}
	r.conn.log(runlog.Info, fmt.Sprintf("Nothing else answers at ports 80 and 443, so public traffic can come in at %s.", addressList(have.Addresses)))
	return g.store.recordAddresses(ctx, r.node.ID, have.Addresses)
}

func addressList(list []netip.Addr) string {
	words := make([]string, len(list))
	for i, a := range list {
		words[i] = a.String()
	}
	return prose.JoinAnd(words)
}

// recordAddresses records the node's addresses public traffic comes in at.
func (s *Store) recordAddresses(ctx context.Context, nodeID uuid.UUID, addresses []netip.Addr) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateway_nodes SET addresses = $2 WHERE node_id = $1`, nodeID, addresses)
	return err
}

// installGatewayAPI makes Velrod's namespace, and puts the Gateway API's types there unless someone else has.
func (g *gatewayRun) installGatewayAPI(ctx context.Context, s *stageChanges, r stageRun) error {
	have, err := s.readGateway(ctx)
	if err != nil {
		return err
	}
	if have.Namespace.Theirs() {
		return errors.New(gateway.NamespaceTaken)
	}
	// A cluster restored to while it was being deleted has it so again, and nothing goes in it until it's gone
	if have.Leaving {
		s.log(runlog.Info, fmt.Sprintf("Waiting for the namespace %s to go, as it's being deleted.", gateway.Namespace))
		if err := waitFor(ctx, addOnTimeout, func() (string, error) {
			now, err := s.readGateway(ctx)
			if now.Leaving {
				return "something in it holds it", nil
			}
			return "", err
		}); err != nil {
			return fmt.Errorf("the namespace %s didn't go in time: %w", gateway.Namespace, err)
		}
	}
	if err := s.change(ctx, kube.Apply, gateway.NamespaceManifest); err != nil {
		return err
	}
	if there := have.Parts[gateway.GatewayAPI.Name]; there.Theirs() {
		s.log(runlog.Info, fmt.Sprintf("The cluster has the Gateway API %s already, put there by someone else, so it stays as it is.", there.Version))
		return nil
	}
	dir, done, err := s.tempDir(ctx)
	defer done()
	if err != nil {
		return err
	}
	file, err := s.download(ctx, dir, gateway.GatewayAPIManifest)
	if err != nil {
		return err
	}
	if err := s.change(ctx, "sha256sum -c --strict -", gateway.GatewayAPISum+"  "+file+"\n"); err != nil {
		return fmt.Errorf("the Gateway API's manifest isn't the one Velrod was tested with: %w", err)
	}
	if file, err = s.labelled(ctx, file); err != nil {
		return err
	}
	return g.apply(ctx, s, r, gateway.GatewayAPI, file)
}

// labelled is a copy of the manifest in file with Velrod's label on its objects, for one that has no way to ask for it.
// They have it from the start, so types Velrod put there are never taken for someone else's. It's in JSON, as kubectl
// label writes objects in YAML with nothing between them.
func (s *stageChanges) labelled(ctx context.Context, file string) (string, error) {
	out := strings.TrimSuffix(file, ".yaml") + ".json"
	return out, s.change(ctx, kubectlVelrod+" label --local --overwrite -o json -f "+remote.Quote(file)+" "+gateway.AddOnLabel+"=gateway > "+remote.Quote(out), "")
}

// installCertManager renders and applies cert-manager's chart, unless someone else put it there.
func (g *gatewayRun) installCertManager(ctx context.Context, s *stageChanges, r stageRun) error {
	have, err := s.readGateway(ctx)
	if err != nil {
		return err
	}
	if there := have.Parts[gateway.CertManager.Name]; there.Theirs() {
		s.log(runlog.Info, fmt.Sprintf("The cluster has cert-manager %s already, put there by someone else, so Velrod uses it.", there.Version))
		return s.restartCertManager(ctx)
	}
	h, done, err := s.helm(ctx)
	defer done()
	if err != nil {
		return err
	}
	file, err := h.render(ctx, "cert-manager", gateway.CertManagerChart, gateway.CertManagerValues, gateway.Namespace, have.Kubernetes)
	if err != nil {
		return err
	}
	if err := g.apply(ctx, s, r, gateway.CertManager, file); err != nil {
		return err
	}
	if err := s.waitForRollout(ctx, gateway.CertManager.Name, gateway.Namespace, "deployment/cert-manager", "deployment/cert-manager-webhook", "deployment/cert-manager-cainjector"); err != nil {
		return err
	}
	return s.restartCertManager(ctx)
}

// restartCertManager restarts cert-manager, whoever put it there, when it started before the Gateway API was there.
func (s *stageChanges) restartCertManager(ctx context.Context) error {
	have, err := s.readGateway(ctx)
	if err != nil || !have.MissedGatewayAPI() {
		return err
	}
	in, controller := have.Controller.Namespace, "deployment/"+have.Controller.Name
	s.log(runlog.Info, "Restarting cert-manager, as it started before the Gateway API was there, which it looks for only then.")
	if err := s.change(ctx, kubectlVelrod+" -n "+remote.Quote(in)+" rollout restart "+remote.Quote(controller), ""); err != nil {
		return err
	}
	return s.waitForRollout(ctx, gateway.CertManager.Name, in, controller)
}

// installEnvoyGateway renders and applies Envoy Gateway's types and controller, from its charts.
func (g *gatewayRun) installEnvoyGateway(ctx context.Context, s *stageChanges, r stageRun) error {
	have, err := s.readGateway(ctx)
	if err != nil {
		return err
	}
	h, done, err := s.helm(ctx)
	defer done()
	if err != nil {
		return err
	}
	types, err := h.render(ctx, "velrod-crds", gateway.EnvoyGatewayCRDsChart, gateway.EnvoyGatewayCRDsValues, gateway.Namespace, have.Kubernetes)
	if err != nil {
		return err
	}
	controller, err := h.render(ctx, "velrod", gateway.EnvoyGatewayChart, gateway.EnvoyGatewayValues(have.ControllerNodes()), gateway.Namespace, have.Kubernetes)
	if err != nil {
		return err
	}
	if types, err = s.labelled(ctx, types); err != nil {
		return err
	}
	// The job that makes its certificates can't change once made, so an update makes it again
	if err := s.change(ctx, kubectlVelrod+" delete job velrod-gateway-helm-certgen --ignore-not-found", ""); err != nil {
		return err
	}
	if err := g.apply(ctx, s, r, gateway.EnvoyGateway, types, controller); err != nil {
		return err
	}
	return s.waitForRollout(ctx, gateway.EnvoyGateway.Name, gateway.Namespace, "deployment/envoy-gateway")
}

// apply applies the release's manifests, in files on the node, and deletes the objects an older release of it had that
// this one doesn't. It records the objects first, so whatever it applies is deleted with them.
func (g *gatewayRun) apply(ctx context.Context, s *stageChanges, r stageRun, release gateway.Release, files ...string) error {
	from := ""
	for _, f := range files {
		from += " -f " + remote.Quote(f)
	}
	out, ok, err := s.read(ctx, kubectlVelrod+" create --dry-run=client -o name"+from)
	if err != nil {
		return err
	}
	objects := strings.Fields(out)
	if !ok || len(objects) == 0 {
		return fmt.Errorf("couldn't list what's in %s %s", release.Name, release.Version)
	}
	before := g.addOns.put(release, objects)
	if err := g.store.recordAddOns(ctx, r.cluster.ID, g.addOns); err != nil {
		return err
	}
	change := Change{Kind: ChangeAddOn, Name: release.Name, Value: release.Version}
	if before.Version != release.Version {
		change.Previous = before.Version
	}
	s.changes = append(s.changes, change)
	if err := s.change(ctx, applyVelrod+from, ""); err != nil {
		return err
	}
	if gone := without(before.Objects, objects); len(gone) > 0 {
		s.log(runlog.Info, fmt.Sprintf("Deleting what %s had before and doesn't now.", release.Name))
		return s.change(ctx, kubectlVelrod+" delete --ignore-not-found "+quoteAll(gone), "")
	}
	return nil
}

// waitForRollout waits for each of the workloads in the namespace, as kubectl names them, to run the Pods it asks for now,
// and no others.
func (s *stageChanges) waitForRollout(ctx context.Context, what, namespace string, workloads ...string) error {
	s.log(runlog.Info, fmt.Sprintf("Waiting for %s to be ready.", what))
	for _, w := range workloads {
		// It watches for as long as it takes, which a request's time would cut short
		out, ok, err := s.read(ctx, fmt.Sprintf("exec 2>&1\n%s -n %s rollout status %s --request-timeout 0 --timeout %s", kubectlVelrod, remote.Quote(namespace), remote.Quote(w), addOnTimeout))
		if err != nil {
			return err
		}
		if !ok {
			return s.notReadyInTime(ctx, what, namespace, w, errors.New(strings.TrimPrefix(remote.LastLine(out), "error: ")))
		}
	}
	return nil
}

// notReadyInTime says a workload wasn't ready in time, with what its namespace last warned of, which is most often why.
func (s *stageChanges) notReadyInTime(ctx context.Context, what, namespace, workload string, err error) error {
	out, _, _ := s.read(ctx, kubectlVelrod+" -n "+remote.Quote(namespace)+" get events --field-selector type=Warning --sort-by=.lastTimestamp -o 'jsonpath={range .items[*]}{.involvedObject.name}: {.message}{\"\\n\"}{end}' | tail -n 1")
	if why := strings.TrimSpace(out); why != "" {
		return fmt.Errorf("%s wasn't ready in time: %w. The last warning there is %s", what, err, why)
	}
	return fmt.Errorf("%s wasn't ready in time: %w; kubectl -n %s describe %s on the node says why", what, err, namespace, workload)
}

// openGateway applies Velrod's own objects, and gives the Envoys' Service the nodes' addresses, which lets public
// traffic in. Where it came in before stays open until the gateway answers at the new ones, so a change that fails leaves
// visitors what they had: the addresses added are KeepWorker's to take out again.
func (g *gatewayRun) openGateway(ctx context.Context, s *stageChanges, r stageRun) error {
	list, err := g.store.gatewayNodes(ctx, r.cluster.ID, picked)
	if err != nil {
		return err
	}
	before, err := g.store.gatewayNodes(ctx, r.cluster.ID, serving)
	if err != nil {
		return err
	}
	var names []string
	for _, n := range r.cluster.Nodes {
		if slices.ContainsFunc(list, func(g GatewayNode) bool { return g.ID == n.ID }) {
			names = append(names, n.Name)
		}
	}
	old, addresses := addressesOf(before), addressesOf(list)
	leaving := without(old, addresses)
	isPicked := func(node string) bool { return slices.Contains(names, node) }

	// A node it's leaving whose Envoy isn't working has no visitors to keep, and would hold up the others'
	ready, err := s.readyEnvoys(ctx)
	if err != nil {
		return err
	}
	if err := s.stopTaking(ctx, func(node string) bool { return isPicked(node) || slices.Contains(ready, node) }); err != nil {
		return err
	}
	if err := s.change(ctx, kubectlVelrod+" label node --overwrite "+quoteAll(names)+" "+gateway.NodeLabel+"=true", ""); err != nil {
		return err
	}
	if err := g.applyGateway(ctx, s, r); err != nil {
		return err
	}
	if err := s.waitForEnvoys(ctx, names); err != nil {
		return err
	}
	if err := s.change(ctx, giveAddresses(slices.Concat(addresses, leaving), ""), ""); err != nil {
		return err
	}
	if err := s.waitForCondition(ctx, answerTimeout, "gateway/velrod", "Programmed"); err != nil {
		return fmt.Errorf("Envoy Gateway didn't open the gateway in time: %w", err)
	}
	if err := s.checkAnswers(ctx, addresses); err != nil {
		return err
	}
	unreached, err := g.checkReach(ctx, old, addresses)
	if err != nil {
		return err
	}
	if len(leaving) > 0 {
		if err := s.change(ctx, giveAddresses(addresses, ""), ""); err != nil {
			return err
		}
	}
	if err := g.store.recordServing(ctx, r.cluster.ID); err != nil {
		return err
	}
	if err := s.stopTaking(ctx, isPicked); err != nil {
		return err
	}
	s.log(runlog.Success, fmt.Sprintf("Public traffic comes in at %s, on ports 80 and 443.", addressList(addresses)))
	if len(unreached) > 0 {
		s.log(runlog.Warning, fmt.Sprintf("Velrod's own server couldn't reach %s on port 80, though the cluster can. If visitors can't either, open ports 80 and 443 to %s in the firewall in between.",
			addressList(unreached), prose.Agree(len(unreached), "it", "them")))
	}
	if err := g.readAuthority(ctx, s, r); err != nil {
		return err
	}
	// Certificates for public names need Let's Encrypt, and nothing else does
	if err := s.waitForCondition(ctx, answerTimeout/2, "issuer/"+gateway.PublicIssuer, "Ready"); err != nil {
		s.log(runlog.Warning, fmt.Sprintf("Let's Encrypt isn't ready to give certificates for public names: %s Everything else works, and cert-manager keeps trying.", prose.Sentence(err)))
		return nil
	}
	s.log(runlog.Info, "Let's Encrypt is ready to give certificates for public names.")
	return nil
}

// readAuthority records the certificate of the cluster's own authority, once it has one, for people to have their browsers
// trust the names it gives certificates for.
func (g *gatewayRun) readAuthority(ctx context.Context, s *stageChanges, r stageRun) error {
	if err := s.waitForCondition(ctx, answerTimeout/2, "certificate/"+gateway.Authority, "Ready"); err != nil {
		return fmt.Errorf("the cluster's own authority has no certificate: %w", err)
	}
	out, ok, err := s.read(ctx, kubectlVelrod+" get secret "+gateway.Authority+` -o 'jsonpath={.data.tls\.crt}' | base64 -d`)
	if err != nil {
		return err
	}
	if block, _ := pem.Decode([]byte(out)); !ok || block == nil || block.Type != "CERTIFICATE" {
		return errors.New("couldn't read the certificate of the cluster's own authority")
	}
	return domains.RecordAuthority(ctx, g.store.pool, r.cluster.ID, out)
}

// addressesOf are the nodes' addresses, in their order.
func addressesOf(list []GatewayNode) []netip.Addr {
	var out []netip.Addr
	for _, n := range list {
		out = append(out, n.Addresses...)
	}
	return out
}

// giveAddresses is the command that gives the Envoys' Service the addresses, as a load balancer's controller does. With
// a version of the Service, as Kubernetes numbers them, it fails once the Service has changed since.
func giveAddresses(addresses []netip.Addr, version string) string {
	return kubectlVelrod + " patch service " + gateway.Workload + " --subresource=status --type=merge -p " + remote.Quote(gateway.Status(addresses, version))
}

// applyGateway applies gateway.Manifest once the cluster takes it: cert-manager's webhook checks its objects, and
// answers a little after its Pod is ready.
func (g *gatewayRun) applyGateway(ctx context.Context, s *stageChanges, r stageRun) error {
	dir, done, err := s.tempDir(ctx)
	defer done()
	if err != nil {
		return err
	}
	file := dir + "/gateway.yaml"
	if err := s.change(ctx, "cat > "+remote.Quote(file), gateway.Manifest); err != nil {
		return err
	}
	if err := waitFor(ctx, answerTimeout, func() (string, error) {
		out, ok, err := s.read(ctx, "exec 2>&1\n"+applyVelrod+" --dry-run=server -f "+remote.Quote(file))
		if err != nil || ok {
			return "", err
		}
		return remote.LastLine(out), nil
	}); err != nil {
		return fmt.Errorf("the cluster didn't take the gateway: %w", err)
	}
	return g.apply(ctx, s, r, gateway.Release{Name: "Velrod's gateway"}, file)
}

// waitForEnvoys waits for a ready Envoy on each of the nodes, then for every node's to be the one asked for now.
func (s *stageChanges) waitForEnvoys(ctx context.Context, names []string) error {
	const envoys = "daemonset/" + gateway.Workload
	s.log(runlog.Info, fmt.Sprintf("Waiting for an Envoy on %s.", prose.JoinAnd(names)))
	if err := waitFor(ctx, addOnTimeout, func() (string, error) {
		ready, err := s.readyEnvoys(ctx)
		if waiting := without(names, ready); err == nil && len(waiting) > 0 {
			return "there's none ready on " + prose.JoinAnd(waiting), nil
		}
		return "", err
	}); err != nil {
		return s.notReadyInTime(ctx, "Envoy", gateway.Namespace, envoys, err)
	}
	return s.waitForRollout(ctx, "Envoy", gateway.Namespace, envoys)
}

// waitForCondition waits for the object in Velrod's namespace to have the condition, and returns what it says when it
// doesn't in time.
func (s *stageChanges) waitForCondition(ctx context.Context, timeout time.Duration, object, condition string) error {
	at := `{.status.conditions[?(@.type=="` + condition + `")]`
	return waitFor(ctx, timeout, func() (string, error) {
		out, _, err := s.read(ctx, kubectlVelrod+" get "+object+" -o 'jsonpath="+at+`.status}{"\t"}`+at+".message}'")
		status, why, _ := strings.Cut(strings.TrimSpace(out), "\t")
		if err != nil || status == "True" {
			return "", err
		}
		return cmp.Or(why, "it says nothing yet"), nil
	})
}

// readyEnvoys are the nodes with a ready Envoy that isn't stopping, none before Envoy Gateway has made any.
func (s *stageChanges) readyEnvoys(ctx context.Context) ([]string, error) {
	out, _, err := s.read(ctx, kubectlVelrod+` get pods -l gateway.envoyproxy.io/owning-gateway-name=velrod -o 'jsonpath={range .items[*]}{.spec.nodeName}{"\t"}{.metadata.deletionTimestamp}{"\t"}{.status.conditions[?(@.type=="Ready")].status}{"\n"}{end}'`)
	var ready []string
	for line := range strings.SplitSeq(out, "\n") {
		if f := strings.Split(line, "\t"); len(f) == 3 && f[1] == "" && f[2] == "True" {
			ready = append(ready, f[0])
		}
	}
	return ready, err
}

// stopTaking takes Velrod's label off the nodes that have it, but for those keep says to, and with it their Envoys.
func (s *stageChanges) stopTaking(ctx context.Context, keep func(node string) bool) error {
	out, ok, err := s.read(ctx, kubectlVelrod+" get nodes -l "+gateway.NodeLabel+" -o 'jsonpath={.items[*].metadata.name}'")
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("couldn't list the nodes public traffic comes in through")
	}
	if leave := slices.DeleteFunc(strings.Fields(out), keep); len(leave) > 0 {
		return s.change(ctx, kubectlVelrod+" label node "+quoteAll(leave)+" "+gateway.NodeLabel+"-", "")
	}
	return nil
}

// checkAnswers makes sure the gateway answers at each address, asked from the control plane. Kubernetes has any of the
// Envoys answer what's asked from inside the cluster, so it says that the cluster takes the address for its own, and
// checkReach whether the node it's on does.
func (s *stageChanges) checkAnswers(ctx context.Context, addresses []netip.Addr) error {
	for _, a := range addresses {
		if err := waitFor(ctx, answerTimeout, func() (string, error) {
			// Envoy has nothing for the address itself, which it says with a 404, and a proxy the node may use isn't asked
			out, _, err := s.read(ctx, "curl --noproxy '*' -s -o /dev/null -w '%{http_code}' --connect-timeout 3 --max-time 5 http://"+a.String()+"/")
			if err != nil || strings.TrimSpace(out) == "404" {
				return "", err
			}
			return "nothing answers there", nil
		}); err != nil {
			return fmt.Errorf("the gateway doesn't answer at http://%s from the control plane: %w. Something in the cluster's network keeps kube-proxy from sending the node's own address on", a, err)
		}
	}
	return nil
}

// checkReach returns those of the addresses that don't answer from where Velrod runs, as with a firewall in between,
// which may be open to visitors. It's an error when none does, though one of old, where public traffic comes in until
// now, still does: visitors would lose what they have.
func (g *gatewayRun) checkReach(ctx context.Context, old, addresses []netip.Addr) (unreached []netip.Addr, err error) {
	reached := func(a netip.Addr) bool { return g.reach(ctx, a) == nil }
	err = waitFor(ctx, answerTimeout/2, func() (string, error) {
		unreached = slices.DeleteFunc(slices.Clone(addresses), reached)
		if len(unreached) < len(addresses) {
			return "", nil
		}
		if i := slices.IndexFunc(old, reached); i >= 0 {
			return fmt.Sprintf("Velrod's own server reaches %s on port 80, where public traffic comes in now, but not %s, so visitors likely couldn't either. "+
				"It still comes in where it did. Open ports 80 and 443 to %s in the firewall in between, then try again",
				old[i], addressList(unreached), prose.Agree(len(unreached), "it", "them")), nil
		}
		return "", nil
	})
	return unreached, err
}

// reachAddress requests an address on port 80, which any answer at all shows is open.
func reachAddress(ctx context.Context, a netip.Addr) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+a.String()+"/", nil)
	if err != nil {
		return err
	}
	// Straight there, as a visitor's request comes, not through a proxy Velrod's server may be behind
	res, err := (&http.Transport{DisableKeepAlives: true}).RoundTrip(req)
	if err != nil {
		return err
	}
	return res.Body.Close()
}
