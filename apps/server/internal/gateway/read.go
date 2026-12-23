package gateway

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/mod/semver"

	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

var (
	// ReadScript prints what Parse reads, on a control plane, after kube.Prelude
	//go:embed read.sh
	ReadScript string
	// NodeScript prints what ParseNode reads, on a node
	//go:embed node.sh
	NodeScript string
	//go:embed users.sh
	usersScript string
	// RemoveDomainsScript deletes what's in the cluster for services' domains, on a control plane, after kube.Prelude
	//go:embed domains.sh
	RemoveDomainsScript string
)

// Reading is what a cluster has that bears on public traffic.
type Reading struct {
	// Kubernetes is the release its API server runs, like 1.37.3
	Kubernetes string
	// Nodes are its Nodes by name
	Nodes map[string]Node
	// ProxyMode is the mode kube-proxy's config names, empty for its default or without kube-proxy
	ProxyMode string
	// Parts are what's there of each release, by its name
	Parts map[string]Part
	// Namespace is the one of Velrod's name, and Leaving whether it's still being deleted
	Namespace Part
	Leaving   bool
	// listenerSets is whether its Gateway API serves ListenerSets
	listenerSets bool
	// certificatesOverGateway is whether its cert-manager has its Gateway API support on
	certificatesOverGateway bool
	// Controller is cert-manager's, empty without one
	Controller Deployed
	// controllerStarted is when that started, and gatewayAPIMade when the newest of the types it looks for was made, as
	// Kubernetes writes times, which sort as text
	controllerStarted, gatewayAPIMade string
	// curl is whether the control plane has it
	curl      bool
	services  []service
	hostPorts []hostPort
}

// Node is a Node as the API server has it.
type Node struct {
	Ready bool
	// TakesWorkloads is whether the scheduler puts Pods there that tolerate nothing
	TakesWorkloads bool
}

// Deployed is a Deployment.
type Deployed struct{ Namespace, Name string }

// Part is one of the projects public traffic needs, or Velrod's namespace for them, as a cluster has it.
type Part struct {
	There bool
	// Ours is whether Velrod put it there
	Ours bool
	// Version is empty when the cluster doesn't say
	Version string
}

// Theirs is whether someone else put it there, which Velrod leaves as it is.
func (p Part) Theirs() bool { return p.There && !p.Ours }

// service is a Service, with those of public traffic's ports it answers at: ports at its addresses, and nodePorts at
// every node's.
type service struct {
	name                        string
	addresses, ports, nodePorts []string
}

// hostPort is a Pod that answers at public traffic's ports on its node.
type hostPort struct {
	name, node string
	ports      []string
}

// Parse reads what ReadScript printed.
func Parse(out string) (Reading, error) {
	s := remote.Sections(out)
	r := Reading{Nodes: map[string]Node{}, Parts: map[string]Part{}, ProxyMode: strings.TrimSpace(s["proxy-mode"])}
	var version struct {
		GitVersion string `json:"gitVersion"`
	}
	if err := json.Unmarshal([]byte(s["version"]), &version); err != nil || !semver.IsValid(version.GitVersion) {
		return Reading{}, errors.New("the API server didn't say which Kubernetes it runs")
	}
	r.Kubernetes = strings.TrimPrefix(version.GitVersion, "v")
	for _, f := range rows(s["nodes"], 4) {
		r.Nodes[f[0]] = Node{Ready: f[1] == "True", TakesWorkloads: f[2] != "true" && !strings.Contains(f[3], "NoSchedule") && !strings.Contains(f[3], "NoExecute")}
	}
	if len(r.Nodes) == 0 {
		return Reading{}, errors.New("the API server listed no Nodes")
	}
	for _, f := range rows(s["namespace"], 2) {
		r.Namespace, r.Leaving = Part{There: true, Ours: f[1] == "gateway"}, f[0] == "Terminating"
	}
	// Each is there when its type is, and Velrod's when it carries Velrod's label
	for release, section := range map[string]string{GatewayAPI.Name: "gateway-api", CertManager.Name: "cert-manager", EnvoyGateway.Name: "envoy-gateway"} {
		for _, f := range rows(s[section], 4) {
			r.Parts[release] = Part{There: true, Ours: f[1] == "gateway", Version: strings.TrimPrefix(f[2], "v")}
			r.gatewayAPIMade = max(r.gatewayAPIMade, f[3])
		}
	}
	for _, f := range rows(s["cert-manager-controller"], 3) {
		p := r.Parts[CertManager.Name]
		p.Version = strings.TrimPrefix(f[2], "v")
		r.Parts[CertManager.Name], r.Controller = p, Deployed{f[0], f[1]}
	}
	for _, f := range rows(s["listener-sets"], 2) {
		r.listenerSets, r.gatewayAPIMade = slices.Contains(strings.Fields(f[0]), "v1"), max(r.gatewayAPIMade, f[1])
	}
	r.controllerStarted, r.curl = strings.TrimSpace(s["cert-manager-started"]), strings.TrimSpace(s["curl"]) != ""
	r.certificatesOverGateway = gatewayAPIOn.MatchString(s["cert-manager-config"])
	for _, f := range rows(s["services"], 4) {
		r.services = append(r.services, service{f[0], strings.Fields(f[1]), publicPorts(f[2]), publicPorts(f[3])})
	}
	for _, f := range rows(s["host-ports"], 3) {
		r.hostPorts = append(r.hostPorts, hostPort{f[0], f[1], publicPorts(f[2])})
	}
	return r, nil
}

// gatewayAPIOn is cert-manager's Gateway API support turned on, by its flag or in its config, as it's been written since
// 1.15 (cert-manager.io/docs/usage/gateway, checked 2026-12-23).
var gatewayAPIOn = regexp.MustCompile(`(?m)^--enable-gateway-api(=true)?$|^\s*enableGatewayAPI:\s*true\s*$|^\s*gatewayAPI:\s*(\{[^}]*enabled:\s*true|\n(\s+\w+:.*\n)*\s+enabled:\s*true\s*$)`)

// rows are the lines of a section that aren't blank, each split at its tabs into n fields.
func rows(section string, n int) [][]string {
	var out [][]string
	for line := range strings.SplitSeq(section, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.SplitN(line, "\t", n)
		for len(f) < n {
			f = append(f, "")
		}
		out = append(out, f)
	}
	return out
}

// publicPorts are those of ports public traffic comes in at.
func publicPorts(ports string) []string {
	return slices.DeleteFunc(strings.Fields(ports), func(p string) bool { return p != "80" && p != "443" })
}

// Problems say what in the cluster keeps Velrod from bringing public traffic in, each a sentence or two, with what to do.
func (r Reading) Problems() []string {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	if semver.Compare(semver.MajorMinor("v"+r.Kubernetes), "v"+OldestKubernetes) < 0 {
		add("The cluster runs Kubernetes %s, and %s needs %s or later. Upgrade the cluster first.", r.Kubernetes, EnvoyGateway.Name, OldestKubernetes)
	}
	if !r.curl {
		add("The control plane has no curl, which Velrod downloads what it installs with. Install it there first, with apt-get install curl ca-certificates.")
	}
	switch {
	case r.Namespace.Theirs():
		add(NamespaceTaken)
	case r.Leaving:
		add("The namespace %s is still being deleted, since public traffic was last turned off. That waits for its Pods, which on a node that's out of reach stay until it's back.", Namespace)
	}
	// In this mode kube-proxy puts a load balancer's addresses on every node, so each would take the others' for its own
	if r.ProxyMode == "ipvs" {
		add("kube-proxy runs in IPVS mode, where nodes can't serve public traffic at their own addresses. Kubernetes has deprecated that mode: " +
			"set mode to nftables or iptables in the ConfigMap kube-proxy in kube-system, then restart kube-proxy.")
	}
	if r.Parts[EnvoyGateway.Name].Theirs() {
		add("The cluster has Envoy Gateway already, put there by someone else, and two of it can't share a cluster. Velrod needs to install its own.")
	}
	if p := r.Parts[GatewayAPI.Name]; p.Theirs() && (!r.listenerSets || p.Version != "" && semver.Compare("v"+p.Version, "v"+OldestGatewayAPI) < 0) {
		add("The cluster has the Gateway API%s, put there by someone else, and Velrod needs %s or later, whose standard channel has ListenerSets. Update it first.",
			said(p.Version), OldestGatewayAPI)
	}
	switch p := r.Parts[CertManager.Name]; {
	case !p.Theirs():
	case p.Version != "" && semver.Compare("v"+p.Version, "v"+OldestCertManager) < 0:
		add("The cluster has cert-manager %s, put there by someone else, and Velrod needs %s or later. Update it first.", p.Version, OldestCertManager)
	case !r.certificatesOverGateway:
		add("The cluster has cert-manager%s, put there by someone else, without its Gateway API support, which Let's Encrypt's checks come through. "+
			"Turn it on with config.gatewayAPI.enabled=true in its chart's values, or --enable-gateway-api on its controller, then restart cert-manager.", said(p.Version))
	}
	return problems
}

// said is a version after a name, or nothing when it's unknown.
func said(version string) string {
	if version == "" {
		return ""
	}
	return " " + version
}

// Uses says what of someone else's Velrod would use as it is.
func (r Reading) Uses() []string {
	var uses []string
	if p := r.Parts[GatewayAPI.Name]; p.Theirs() {
		uses = append(uses, fmt.Sprintf("The cluster has the Gateway API%s already, so Velrod uses it and leaves it as it is.", said(p.Version)))
	}
	if p := r.Parts[CertManager.Name]; p.Theirs() {
		but := "."
		if !r.Parts[GatewayAPI.Name].There {
			but = ", but for a restart once the Gateway API is there, which it looks for only as it starts."
		}
		uses = append(uses, fmt.Sprintf("The cluster has cert-manager%s already, so Velrod gets certificates through it and leaves it as it is%s", said(p.Version), but))
	}
	return uses
}

// MissedGatewayAPI is whether cert-manager started before the Gateway API's types were there, which it looks for only
// then (cert-manager.io/docs/usage/gateway, checked 2026-12-23).
func (r Reading) MissedGatewayAPI() bool {
	return r.controllerStarted != "" && r.gatewayAPIMade != "" && r.controllerStarted <= r.gatewayAPIMade
}

// Installs are the releases Velrod puts in the cluster: those someone else hasn't.
func (r Reading) Installs() []Release {
	return slices.DeleteFunc(slices.Clone(Releases), func(release Release) bool { return r.Parts[release.Name].Theirs() })
}

// UsersScript prints what ParseUsers reads, on a control plane, after kube.Prelude: what else in the cluster uses the
// release of that name.
func UsersScript(release string) string {
	i := slices.IndexFunc(Releases, func(r Release) bool { return r.Name == release })
	return "types=" + remote.Quote(Releases[i].types) + " controller=" + remote.Quote(Releases[i].controller) + "\n" + usersScript
}

// ParseUsers names a few of the objects that neither Velrod's namespace nor a project's holds, as UsersScript printed
// them.
func ParseUsers(out string) []string {
	var users []string
	for _, f := range rows(out, 3) {
		users = append(users, "the "+f[0]+" "+strings.TrimPrefix(f[1]+"/"+f[2], "/"))
	}
	return users
}

// ControllerNodes is how many of the nodes can run Envoy Gateway's controller.
func (r Reading) ControllerNodes() int {
	n := 0
	for _, node := range r.Nodes {
		if node.Ready {
			n++
		}
	}
	return n
}

// NodeReading is what a node has that bears on public traffic coming in through it.
type NodeReading struct {
	// Addresses are its own IPv4 addresses that visitors could reach it at
	Addresses []netip.Addr
	// listening are the programs on the node that listen at ports 80 or 443, each as nginx on port 80
	listening []string
}

// Links the cluster or a container runtime makes, whose addresses no visitor comes in at
var insideLinks = []string{"cni", "flannel", "cilium", "lxc", "veth", "docker", "br-", "virbr", "kube-ipvs", "cali", "tunl", "vxlan", "nodelocaldns", "podman"}

var listeningProgram = regexp.MustCompile(`\(\("([^"]+)"`)

// ParseNode reads what NodeScript printed, leaving out addresses in the networks inside, the cluster's own.
func ParseNode(out string, inside ...netip.Prefix) (NodeReading, error) {
	s := remote.Sections(out)
	var r NodeReading
	for line := range strings.SplitSeq(s["listening"], "\n") {
		f := strings.Fields(line)
		if len(f) < 4 {
			continue
		}
		host, port, ok := cutLast(f[3], ":")
		// What only the node itself reaches stays where it is
		if ip, err := netip.ParseAddr(strings.Trim(host, "[]")); !ok || err == nil && ip.IsLoopback() {
			continue
		}
		program := "something"
		if m := listeningProgram.FindStringSubmatch(line); m != nil {
			program = m[1]
		}
		if at := program + " on port " + port; !slices.Contains(r.listening, at) {
			r.listening = append(r.listening, at)
		}
	}
	var links []struct {
		Name  string `json:"ifname"`
		Addrs []struct {
			Local netip.Addr `json:"local"`
		} `json:"addr_info"`
	}
	if err := json.Unmarshal([]byte(s["addresses"]), &links); err != nil {
		return NodeReading{}, fmt.Errorf("couldn't read the node's addresses: %w", err)
	}
	for _, l := range links {
		if slices.ContainsFunc(insideLinks, func(prefix string) bool { return strings.HasPrefix(l.Name, prefix) }) {
			continue
		}
		for _, a := range l.Addrs {
			if a.Local.IsValid() && !slices.ContainsFunc(inside, func(p netip.Prefix) bool { return p.Contains(a.Local) }) {
				r.Addresses = append(r.Addresses, a.Local)
			}
		}
	}
	return r, nil
}

func cutLast(s, sep string) (before, after string, found bool) {
	if i := strings.LastIndex(s, sep); i >= 0 {
		return s[:i], s[i+len(sep):], true
	}
	return s, "", false
}

// Problem says what on the node itself keeps public traffic from coming in through it, or nothing.
func (n NodeReading) Problem() string { return n.problem(nil) }

// problem is Problem's, with what of the cluster's answers at the node's ports too.
func (n NodeReading) problem(cluster []string) string {
	if len(n.Addresses) == 0 {
		return "It has no IPv4 address a visitor could reach."
	}
	if taken := slices.Concat(n.listening, cluster); len(taken) > 0 {
		return fmt.Sprintf("Public traffic needs its ports 80 and 443, and it has %s already.", prose.JoinAnd(taken))
	}
	return ""
}

// NodeProblem says what keeps public traffic from coming in through the node name, or nothing.
func (r Reading) NodeProblem(name string, n NodeReading) string {
	node, there := r.Nodes[name]
	switch {
	case !there:
		return "The API server has no Node for it, so it's out of the cluster."
	case !node.Ready:
		return "Its Node isn't Ready."
	}
	var taken []string
	for _, p := range r.hostPorts {
		if len(p.ports) > 0 && p.node == name && !strings.HasPrefix(p.name, Namespace+"/") {
			taken = append(taken, "the Pod "+p.name+" on "+portList(p.ports))
		}
	}
	for _, s := range r.services {
		here := slices.ContainsFunc(n.Addresses, func(a netip.Addr) bool { return slices.Contains(s.addresses, a.String()) })
		ports := slices.DeleteFunc([]string{"80", "443"}, func(p string) bool {
			return !slices.Contains(s.nodePorts, p) && !(here && slices.Contains(s.ports, p))
		})
		if len(ports) > 0 && s.name != Namespace+"/"+Workload {
			taken = append(taken, "the Service "+s.name+" on "+portList(ports))
		}
	}
	return n.problem(taken)
}

func portList(ports []string) string {
	return prose.Agree(len(ports), "port ", "ports ") + prose.JoinAnd(ports)
}
