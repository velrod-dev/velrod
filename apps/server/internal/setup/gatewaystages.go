package setup

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/gateway"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

// kubectlVelrod is kubectl in Velrod's namespace, with a request's time for what the API server takes longer over
const kubectlVelrod = "kubectl --kubeconfig " + adminConf + " --cache-dir /dev/null --request-timeout 60s -n " + gateway.Namespace

// Tests shorten these
var (
	// addOnTimeout is how long each of the gateway's workloads has to be ready, which takes pulling its images
	addOnTimeout = 10 * time.Minute
	// answerTimeout is how long the gateway has to answer at a node's address once its Envoy is ready
	answerTimeout = 2 * time.Minute
	// namespaceTimeout is how long Velrod waits for its namespace to go
	namespaceTimeout = time.Minute
)

// gatewayRun is one run that brings public traffic into a cluster, as its stages see it.
type gatewayRun struct {
	store *Store
	// before are the changes earlier runs recorded, by the name of what they installed
	before map[string]Change
	// reach requests a node's address from where Velrod runs
	reach func(ctx context.Context, address netip.Addr) error
}

func (g *gatewayRun) runStage(ctx context.Context, r stageRun, stage string) ([]Change, error) {
	s := &stageChanges{node: r.conn, suffix: ".velrod-" + r.runID.String()[:8]}
	if stage == StagePorts {
		return nil, g.readPorts(ctx, r)
	}
	have, err := s.readGateway(ctx)
	if err != nil {
		return nil, err
	}
	switch stage {
	case StageGatewayAPI:
		err = g.installGatewayAPI(ctx, s, have)
	case StageCertManager:
		err = g.installCertManager(ctx, s, have)
	case StageEnvoyGateway:
		err = g.installEnvoyGateway(ctx, s, have)
	case StageGateway:
		err = g.openGateway(ctx, s, r)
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
func (g *gatewayRun) installGatewayAPI(ctx context.Context, s *stageChanges, have gateway.Reading) error {
	s.record(Change{Kind: ChangeAddOn, Name: "Velrod's namespace", Value: gateway.Namespace, Objects: []string{"namespace/" + gateway.Namespace}})
	if err := s.change(ctx, kube.Apply, gateway.NamespaceManifest); err != nil {
		return err
	}
	if have.GatewayAPI.Theirs() {
		s.log(runlog.Info, fmt.Sprintf("The cluster has the Gateway API %s already, put there by someone else, so it stays as it is.", have.GatewayAPI.Version))
		return nil
	}
	dir := "/var/tmp/" + strings.TrimPrefix(s.suffix, ".")
	if err := s.change(ctx, "install -d -m 0700 "+remote.Quote(dir), ""); err != nil {
		return err
	}
	defer func() { _ = s.change(context.WithoutCancel(ctx), "rm -rf "+remote.Quote(dir), "") }()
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
	return g.apply(ctx, s, gateway.GatewayAPI, file)
}

// labelled is a copy of the manifest in file with Velrod's label on its objects, for one that has no way to ask for it.
// They have it from the start, so types Velrod put there are never taken for someone else's. It's in JSON, as kubectl
// label writes objects in YAML with nothing between them.
func (s *stageChanges) labelled(ctx context.Context, file string) (string, error) {
	out := strings.TrimSuffix(file, ".yaml") + ".json"
	return out, s.change(ctx, kubectlVelrod+" label --local --overwrite -o json -f "+remote.Quote(file)+" "+gateway.AddOnLabel+"=gateway > "+remote.Quote(out), "")
}

// installCertManager renders and applies cert-manager's chart, unless someone else put it there.
func (g *gatewayRun) installCertManager(ctx context.Context, s *stageChanges, have gateway.Reading) error {
	if have.CertManager.Theirs() {
		s.log(runlog.Info, fmt.Sprintf("The cluster has cert-manager %s already, put there by someone else, so Velrod uses it and leaves it as it is.", have.CertManager.Version))
		return nil
	}
	h, done, err := s.helm(ctx)
	defer done()
	if err != nil {
		return err
	}
	file, err := h.render(ctx, "cert-manager", gateway.CertManagerChart, gateway.CertManagerValues, have.Kubernetes)
	if err != nil {
		return err
	}
	if err := g.apply(ctx, s, gateway.CertManager, file); err != nil {
		return err
	}
	return s.waitReady(ctx, gateway.CertManager, "deployment/cert-manager", "deployment/cert-manager-webhook", "deployment/cert-manager-cainjector")
}

// installEnvoyGateway renders and applies Envoy Gateway's types and controller, from its charts.
func (g *gatewayRun) installEnvoyGateway(ctx context.Context, s *stageChanges, have gateway.Reading) error {
	h, done, err := s.helm(ctx)
	defer done()
	if err != nil {
		return err
	}
	types, err := h.render(ctx, "velrod-crds", gateway.EnvoyGatewayCRDsChart, gateway.EnvoyGatewayCRDsValues, have.Kubernetes)
	if err != nil {
		return err
	}
	controller, err := h.render(ctx, "velrod", gateway.EnvoyGatewayChart, gateway.EnvoyGatewayValues(have.ControllerNodes()), have.Kubernetes)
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
	if err := g.apply(ctx, s, gateway.EnvoyGateway, types, controller); err != nil {
		return err
	}
	return s.waitReady(ctx, gateway.EnvoyGateway, "deployment/envoy-gateway")
}

// render renders the chart with values, for the namespace and the Kubernetes release given, into a file.
func (h helm) render(ctx context.Context, name, chart, values, kubernetes string) (string, error) {
	file, valuesFile := h.dir+"/"+name+".yaml", h.dir+"/"+name+"-values.yaml"
	if err := h.n.change(ctx, "cat > "+remote.Quote(valuesFile), values); err != nil {
		return "", err
	}
	h.n.log(runlog.Info, fmt.Sprintf("Rendering %s, with these values:", chart))
	for line := range strings.SplitSeq(strings.TrimSpace(values), "\n") {
		h.n.log(runlog.Info, "  "+line)
	}
	_, ok, err := h.n.read(ctx, h.command(fmt.Sprintf("template %s %s --namespace %s --kube-version %s --values %s > %s",
		name, remote.Quote(chart), gateway.Namespace, kubernetes, remote.Quote(valuesFile), remote.Quote(file))))
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("Helm couldn't render %s: %s", chart, h.why(ctx))
	}
	return file, nil
}

func (s *stageChanges) record(c Change) { s.changes = append(s.changes, c) }

// apply applies the manifests in files, on the node, recording their objects first so whatever it applies is deleted with
// them, and deletes those an older release of it had that this one doesn't.
func (g *gatewayRun) apply(ctx context.Context, s *stageChanges, release gateway.Release, files ...string) error {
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
	before := g.before[release.Name]
	change := Change{Kind: ChangeAddOn, Name: release.Name, Value: release.Version, Objects: objects}
	if before.Value != release.Version {
		change.Previous = before.Value
	}
	s.record(change)
	if err := s.change(ctx, strings.TrimSuffix(kube.Apply, " -f -")+from, ""); err != nil {
		return err
	}
	if gone := without(before.Objects, objects); len(gone) > 0 {
		s.log(runlog.Info, fmt.Sprintf("%s %s had objects %s doesn't.", release.Name, before.Value, release.Version))
		return s.change(ctx, kubectlVelrod+" delete --ignore-not-found "+quoteAll(gone), "")
	}
	return nil
}

// workloadStatus is what a Deployment says of its Pods.
type workloadStatus struct {
	Metadata struct {
		Generation int64 `json:"generation"`
	} `json:"metadata"`
	Spec struct {
		Replicas *int `json:"replicas"`
	} `json:"spec"`
	Status struct {
		ObservedGeneration int64 `json:"observedGeneration"`
		UpdatedReplicas    int   `json:"updatedReplicas"`
		AvailableReplicas  int   `json:"availableReplicas"`
		Replicas           int   `json:"replicas"`
	} `json:"status"`
}

// waitReady waits for the release's workloads to run its Pods, and only those.
func (s *stageChanges) waitReady(ctx context.Context, release gateway.Release, workloads ...string) error {
	s.log(runlog.Info, fmt.Sprintf("Waiting for %s to be ready.", release.Name))
	for _, w := range workloads {
		if err := waitFor(ctx, addOnTimeout, func() (string, error) {
			d, ok, err := s.workload(ctx, w)
			if err != nil || !ok {
				return w + " isn't there yet", err
			}
			want := 1
			if d.Spec.Replicas != nil {
				want = *d.Spec.Replicas
			}
			if st := d.Status; st.ObservedGeneration < d.Metadata.Generation || st.UpdatedReplicas < want || st.AvailableReplicas < want || st.Replicas > want {
				return fmt.Sprintf("%s has %d of its %s ready", w, st.AvailableReplicas, prose.Plural(want, "Pod", "Pods")), nil
			}
			return "", nil
		}); err != nil {
			return s.notReadyInTime(ctx, release.Name, w, err)
		}
	}
	return nil
}

func (s *stageChanges) workload(ctx context.Context, name string) (workloadStatus, bool, error) {
	var w workloadStatus
	out, ok, err := s.read(ctx, kubectlVelrod+" get "+remote.Quote(name)+" -o json")
	if err != nil || !ok {
		return w, false, err
	}
	return w, true, json.Unmarshal([]byte(out), &w)
}

// notReadyInTime says a workload wasn't ready in time, with what its namespace last warned of, which is most often why.
func (s *stageChanges) notReadyInTime(ctx context.Context, what, workload string, err error) error {
	out, _, _ := s.read(ctx, kubectlVelrod+" get events --field-selector type=Warning --sort-by=.lastTimestamp -o 'jsonpath={range .items[*]}{.involvedObject.name}: {.message}{\"\\n\"}{end}' | tail -n 1")
	if why := strings.TrimSpace(out); why != "" {
		return fmt.Errorf("%s wasn't ready in time: %w. The last warning there is %s", what, err, why)
	}
	return fmt.Errorf("%s wasn't ready in time: %w; kubectl -n %s describe %s on the node says why", what, err, gateway.Namespace, workload)
}

// openGateway applies Velrod's own objects, and gives the Envoys' Service the nodes' addresses, which lets public
// traffic in. New nodes take it before those it no longer comes in through stop.
func (g *gatewayRun) openGateway(ctx context.Context, s *stageChanges, r stageRun) error {
	list, err := g.store.gatewayNodes(ctx, r.cluster.ID)
	if err != nil {
		return err
	}
	var names []string
	var addresses []netip.Addr
	for _, n := range r.cluster.Nodes {
		if i := slices.IndexFunc(list, func(g GatewayNode) bool { return g.ID == n.ID }); i >= 0 {
			names, addresses = append(names, n.Name), append(addresses, list[i].Addresses...)
		}
	}
	if len(names) == 0 {
		return ErrNoGatewayNodes
	}
	picked := func(node string) bool { return slices.Contains(names, node) }

	// A node it's leaving whose Envoy isn't working has no visitors to keep, and would hold up the others'
	envoys, err := s.envoys(ctx)
	if err != nil {
		return err
	}
	if err := s.stopTaking(ctx, func(node string) bool { return picked(node) || envoys[node].ready }); err != nil {
		return err
	}
	if err := s.change(ctx, kubectlVelrod+" label node --overwrite "+quoteAll(names)+" "+gateway.NodeLabel+"=true", ""); err != nil {
		return err
	}
	if err := s.applyGateway(ctx); err != nil {
		return err
	}
	if err := s.waitForEnvoys(ctx, names); err != nil {
		return err
	}
	if err := s.change(ctx, kubectlVelrod+" patch service "+gateway.Workload+" --subresource=status --type=merge -p "+remote.Quote(gateway.Status(addresses)), ""); err != nil {
		return err
	}
	if err := s.waitForCondition(ctx, answerTimeout, "gateway/velrod", "Programmed"); err != nil {
		return fmt.Errorf("Envoy Gateway didn't open the gateway in time: %w", err)
	}
	if err := s.stopTaking(ctx, picked); err != nil {
		return err
	}
	if err := g.checkAnswers(ctx, s, addresses); err != nil {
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

// applyGateway applies gateway.Manifest once the cluster takes it: cert-manager's webhook checks its objects, and
// answers a little after its Pod is ready.
func (s *stageChanges) applyGateway(ctx context.Context) error {
	s.record(Change{Kind: ChangeAddOn, Name: "Velrod's gateway", Objects: gatewayObjects})
	if err := waitFor(ctx, answerTimeout, func() (string, error) {
		out, ok, err := s.read(ctx, "exec 2>&1\n"+kube.Apply+" <<'VELROD'\n"+gateway.Manifest+"VELROD\n")
		if err != nil || ok {
			return "", err
		}
		return remote.LastLine(out), nil
	}); err != nil {
		return fmt.Errorf("the cluster didn't take the gateway: %w", err)
	}
	s.log(runlog.Info, "Applied Velrod's gateway, with what it asks of Envoy and cert-manager.")
	return nil
}

// waitForEnvoys waits for an Envoy to be ready on each of the nodes.
func (s *stageChanges) waitForEnvoys(ctx context.Context, names []string) error {
	s.log(runlog.Info, fmt.Sprintf("Waiting for an Envoy on %s.", prose.JoinAnd(names)))
	if err := waitFor(ctx, addOnTimeout, func() (string, error) {
		envoys, err := s.envoys(ctx)
		if err != nil {
			return "", err
		}
		waiting := slices.DeleteFunc(slices.Clone(names), func(n string) bool { return envoys[n].ready && envoys[n].current })
		if len(waiting) > 0 {
			return "there's none ready on " + prose.JoinAnd(waiting), nil
		}
		return "", nil
	}); err != nil {
		return s.notReadyInTime(ctx, "Envoy", "daemonset/"+gateway.Workload, err)
	}
	return nil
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

// envoy is the Envoy on a node.
type envoy struct {
	ready bool
	// current is whether it runs what the DaemonSet asks for now, rather than before it last changed
	current bool
}

// envoys are the nodes' Envoys, by node, none before Envoy Gateway has made the DaemonSet. A node that's getting a new
// one has the new one's here.
func (s *stageChanges) envoys(ctx context.Context) (map[string]envoy, error) {
	generation, there, err := s.read(ctx, kubectlVelrod+" get daemonset "+gateway.Workload+` -o 'jsonpath={.metadata.annotations.deprecated\.daemonset\.template\.generation}'`)
	if err != nil || !there {
		return nil, err
	}
	out, _, err := s.read(ctx, kubectlVelrod+` get pods -l gateway.envoyproxy.io/owning-gateway-name=velrod -o 'jsonpath={range .items[*]}{.spec.nodeName}{"\t"}{.metadata.labels.pod-template-generation}{"\t"}{.metadata.deletionTimestamp}{"\t"}{.status.conditions[?(@.type=="Ready")].status}{"\n"}{end}'`)
	if err != nil {
		return nil, err
	}
	found := map[string]envoy{}
	for line := range strings.SplitSeq(out, "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 4 || f[0] == "" || f[2] != "" {
			continue
		}
		e := envoy{ready: f[3] == "True", current: f[1] == strings.TrimSpace(generation)}
		if have, ok := found[f[0]]; !ok || e.current && !have.current {
			found[f[0]] = e
		}
	}
	return found, nil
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

// gatewayObjects are the objects in gateway.Manifest, which go in this order: what Envoy and cert-manager made for them
// first, while both are there to clean up.
var gatewayObjects = []string{
	"gateway.gateway.networking.k8s.io/velrod", "clienttrafficpolicy.gateway.envoyproxy.io/velrod", "backendtrafficpolicy.gateway.envoyproxy.io/velrod",
	"gatewayclass.gateway.networking.k8s.io/velrod", "envoyproxy.gateway.envoyproxy.io/velrod", "certificate.cert-manager.io/velrod-authority",
	"issuer.cert-manager.io/velrod-private", "issuer.cert-manager.io/velrod-self-signed", "issuer.cert-manager.io/" + gateway.PublicIssuer,
}

// checkAnswers makes sure the gateway answers at each address, asked from the control plane, and says when it doesn't
// from where Velrod runs, as a firewall in between would have it.
func (g *gatewayRun) checkAnswers(ctx context.Context, s *stageChanges, addresses []netip.Addr) error {
	var unreachable []netip.Addr
	for _, a := range addresses {
		if err := waitFor(ctx, answerTimeout, func() (string, error) {
			// Envoy has nothing for the address itself, which it says with a 404
			out, _, err := s.read(ctx, "curl -s -o /dev/null -w '%{http_code}' --connect-timeout 3 --max-time 5 http://"+a.String()+"/")
			if err != nil || strings.TrimSpace(out) == "404" {
				return "", err
			}
			return "nothing answers there", nil
		}); err != nil {
			return fmt.Errorf("the gateway doesn't answer at http://%s from the control plane: %w. Something in the cluster's network keeps kube-proxy from sending the node's own address on", a, err)
		}
		if err := g.reach(ctx, a); err != nil {
			unreachable = append(unreachable, a)
		}
	}
	s.log(runlog.Success, fmt.Sprintf("Public traffic comes in at %s, on ports 80 and 443.", addressList(addresses)))
	if len(unreachable) > 0 {
		s.log(runlog.Warning, fmt.Sprintf("Velrod's own server couldn't reach %s on port 80, though the cluster can. If visitors can't either, open ports 80 and 443 to %s in the firewall in between.",
			addressList(unreachable), prose.Agree(len(unreachable), "it", "them")))
	}
	return nil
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
