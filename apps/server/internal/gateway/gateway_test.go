package gateway

import (
	"net/netip"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"golang.org/x/mod/semver"
	"k8s.io/client-go/util/jsonpath"
	"sigs.k8s.io/yaml"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
)

// What a fresh cluster of Velrod's prints: Kubernetes with kube-proxy, and nothing of public traffic's
const fresh = `=== version
{"major":"1","minor":"37","gitVersion":"v1.37.3"}
=== nodes
cp-1	True		NoSchedule
worker-1	True		
worker-2	False	true	NoSchedule NoExecute
=== namespace
=== proxy-mode
=== curl
/usr/bin/curl
=== gateway-api
=== listener-sets
=== envoy-gateway
=== cert-manager
=== cert-manager-controller

=== cert-manager-config
=== cert-manager-started
=== services
default/kubernetes	 	443	
shop-production/web	 	80	
=== host-ports
`

// with is fresh with the sections given in place of its own.
func with(sections map[string]string) string {
	out := fresh
	for name, body := range sections {
		head := "=== " + name + "\n"
		i := strings.Index(out, head) + len(head)
		rest := out[i:]
		if j := strings.Index(rest, "=== "); j >= 0 {
			rest = rest[j:]
		} else {
			rest = ""
		}
		out = out[:i] + body + "\n" + rest
	}
	return out
}

func parse(t *testing.T, out string) Reading {
	t.Helper()
	r, err := Parse(out)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestAFreshClusterTakesIt(t *testing.T) {
	r := parse(t, fresh)
	if p := r.Problems(); len(p) > 0 {
		t.Errorf("problems: %q", p)
	}
	if u := r.Uses(); len(u) > 0 {
		t.Errorf("uses: %q", u)
	}
	want := map[string]Node{"cp-1": {Ready: true}, "worker-1": {Ready: true, TakesWorkloads: true}, "worker-2": {}}
	for name, n := range want {
		if r.Nodes[name] != n {
			t.Errorf("%s = %+v, want %+v", name, r.Nodes[name], n)
		}
	}
	if n := r.ControllerNodes(); n != 2 {
		t.Errorf("ControllerNodes = %d", n)
	}
}

func TestParseSaysWhatItCouldNotRead(t *testing.T) {
	for _, out := range []string{"", with(map[string]string{"version": "The connection was refused"}), with(map[string]string{"nodes": ""})} {
		if _, err := Parse(out); err == nil {
			t.Errorf("no error for %q", out)
		}
	}
}

func TestProblems(t *testing.T) {
	const theirCertManager = "certificates.cert-manager.io\t"
	for name, tt := range map[string]struct {
		sections map[string]string
		problem  string
		uses     int
	}{
		"an old Kubernetes":                    {map[string]string{"version": `{"gitVersion":"v1.33.9"}`}, "runs Kubernetes 1.33.9", 0},
		"Velrod's namespace on its way out":    {map[string]string{"namespace": "Terminating\tgateway"}, "still being deleted", 0},
		"Velrod's namespace in use":            {map[string]string{"namespace": "Active\tgateway"}, "", 0},
		"someone else's namespace of its name": {map[string]string{"namespace": "Active\t"}, "that Velrod didn't make", 0},
		"theirs on its way out":                {map[string]string{"namespace": "Terminating\t"}, "that Velrod didn't make", 0},
		"IPVS":                                 {map[string]string{"proxy-mode": "ipvs"}, "IPVS mode", 0},
		"nftables":                             {map[string]string{"proxy-mode": "nftables"}, "", 0},
		"someone else's Envoy Gateway":         {map[string]string{"envoy-gateway": "envoyproxies.gateway.envoyproxy.io\t"}, "Envoy Gateway already", 0},
		"Velrod's own":                         {map[string]string{"envoy-gateway": "envoyproxies.gateway.envoyproxy.io\tgateway", "gateway-api": "gateways\tgateway\tv1.6.1\t", "listener-sets": "v1", "cert-manager": theirCertManager + "gateway"}, "", 0},
		"someone else's Gateway API":           {map[string]string{"gateway-api": "gateways\t\tv1.5.1\t", "listener-sets": "v1"}, "", 1},
		"an old Gateway API":                   {map[string]string{"gateway-api": "gateways\t\tv1.2.0\t", "listener-sets": ""}, "Gateway API 1.2.0", 1},
		"a Gateway API that says no version":   {map[string]string{"gateway-api": "gateways\t\t\t2026-12-23T10:00:00Z", "listener-sets": "v1 v1alpha1\t2026-12-23T10:00:00Z"}, "", 1},
		"an old one that says none":            {map[string]string{"gateway-api": "gateways\t\t\t", "listener-sets": "v1alpha1"}, "needs 1.5.0 or later", 1},
		"no curl":                              {map[string]string{"curl": ""}, "has no curl", 0},
		"someone else's cert-manager, ready":   {map[string]string{"cert-manager": theirCertManager, "cert-manager-controller": "cert-manager\tcert-manager\tv1.19.2", "cert-manager-config": "--v=2\n--enable-gateway-api"}, "", 1},
		"its config, ready":                    {map[string]string{"cert-manager": theirCertManager, "cert-manager-controller": "cert-manager\tcert-manager\tv1.22.0", "cert-manager-config": "--config=/c\napiVersion: x\ngatewayAPI:\n  enableListenerSet: true\n  enabled: true\nkind: y"}, "", 1},
		"its config, off":                      {map[string]string{"cert-manager": theirCertManager, "cert-manager-controller": "cert-manager\tcert-manager\tv1.22.0", "cert-manager-config": "apiVersion: x\ngatewayAPI:\n  enabled: false\nother:\n  enabled: true"}, "without its Gateway API support", 1},
		"someone else's cert-manager, not yet": {map[string]string{"cert-manager": theirCertManager, "cert-manager-controller": "cert-manager\tcert-manager\tv1.19.2", "cert-manager-config": "--v=2"}, "without its Gateway API support", 1},
		"an old cert-manager":                  {map[string]string{"cert-manager": theirCertManager, "cert-manager-controller": "cert-manager\tcert-manager\tv1.12.0"}, "needs 1.15.0 or later", 1},
	} {
		t.Run(name, func(t *testing.T) {
			r := parse(t, with(tt.sections))
			problems := r.Problems()
			switch {
			case tt.problem == "" && len(problems) > 0:
				t.Errorf("problems: %q", problems)
			case tt.problem != "" && (len(problems) != 1 || !strings.Contains(problems[0], tt.problem)):
				t.Errorf("problems: %q, want one with %q", problems, tt.problem)
			}
			if tt.uses > 0 && len(r.Uses()) != tt.uses {
				t.Errorf("uses: %q", r.Uses())
			}
		})
	}
}

const quiet = "=== listening\n=== addresses\n"

func TestParseNode(t *testing.T) {
	r, err := ParseNode(`=== listening
LISTEN 0      511          0.0.0.0:80        0.0.0.0:*    users:(("nginx",pid=812,fd=6),("nginx",pid=811,fd=6))
LISTEN 0      511             [::]:80           [::]:*    users:(("nginx",pid=812,fd=7))
LISTEN 0      128        127.0.0.1:443       0.0.0.0:*    users:(("sshuttle",pid=9,fd=3))
=== addresses
[{"ifname":"eth0","addr_info":[{"local":"192.168.122.47"}]},{"ifname":"eth1","addr_info":[{"local":"10.0.0.4"},{"local":"203.0.113.7"}]},
 {"ifname":"docker0","addr_info":[{"local":"172.17.0.1"}]},{"ifname":"cni0","addr_info":[{"local":"10.244.1.1"}]},{"ifname":"odd0","addr_info":[{"local":"10.244.9.9"}]},{}]
`, netip.MustParsePrefix("10.244.0.0/16"), netip.MustParsePrefix("10.96.0.0/12"))
	if err != nil {
		t.Fatal(err)
	}
	want := []netip.Addr{netip.MustParseAddr("192.168.122.47"), netip.MustParseAddr("10.0.0.4"), netip.MustParseAddr("203.0.113.7")}
	if !slices.Equal(r.Addresses, want) {
		t.Errorf("addresses = %v", r.Addresses)
	}
	if !slices.Equal(r.listening, []string{"nginx on port 80"}) {
		t.Errorf("listening = %q", r.listening)
	}
	if _, err := ParseNode(quiet); err == nil {
		t.Error("no error for a node that didn't say its addresses")
	}
}

func TestNodeProblem(t *testing.T) {
	at := NodeReading{Addresses: []netip.Addr{netip.MustParseAddr("192.168.122.47")}}
	r := parse(t, with(map[string]string{
		"services": "shop/edge\t192.168.122.47 \t443 8443\t31443 31843\nshop/far\t192.168.122.99 \t443\t\nshop/db\t192.168.122.47 \t5432\t\nshop/given\t 192.168.122.48\t80 443\t\n" +
			"velrod-system/velrod-gateway\t192.168.122.47 \t80 443\t",
		"host-ports": "kube-system/proxy-abc\tworker-1\t80\nvelrod-system/x\tworker-1\t80",
	}))
	for name, tt := range map[string]struct {
		r    Reading
		node string
		n    NodeReading
		want string
	}{
		"free":               {parse(t, fresh), "worker-1", at, ""},
		"not in the cluster": {parse(t, fresh), "worker-9", at, "The API server has no Node for it, so it's out of the cluster."},
		"not ready":          {parse(t, fresh), "worker-2", at, "Its Node isn't Ready."},
		"without addresses":  {parse(t, fresh), "worker-1", NodeReading{}, "It has no IPv4 address a visitor could reach."},
		"taken": {r, "worker-1", NodeReading{Addresses: at.Addresses, listening: []string{"nginx on port 80"}},
			"Public traffic needs its ports 80 and 443, and it has nginx on port 80, the Pod kube-system/proxy-abc on port 80 and the Service shop/edge on port 443 already."},
		"given an address": {r, "cp-1", NodeReading{Addresses: []netip.Addr{netip.MustParseAddr("192.168.122.48")}},
			"Public traffic needs its ports 80 and 443, and it has the Service shop/given on ports 80 and 443 already."},
		"a port on every node": {parse(t, with(map[string]string{"services": "shop/web\t \t8080\t80"})), "worker-1", at,
			"Public traffic needs its ports 80 and 443, and it has the Service shop/web on port 80 already."},
		"a port on every node, and at its address": {parse(t, with(map[string]string{"services": "shop/web\t192.168.122.47 \t80\t80"})), "worker-1", at,
			"Public traffic needs its ports 80 and 443, and it has the Service shop/web on port 80 already."},
		"another node's": {r, "cp-1", NodeReading{Addresses: []netip.Addr{netip.MustParseAddr("192.168.122.254")}}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := tt.r.NodeProblem(tt.node, tt.n); got != tt.want {
				t.Errorf("NodeProblem = %q\nwant %q", got, tt.want)
			}
		})
	}
}

// printed is what the section of ReadScript that asks kubectl for a list prints for the objects, in YAML, as kubectl
// evaluates its template.
func printed(t *testing.T, section, objects string) string {
	t.Helper()
	_, rest, _ := strings.Cut(ReadScript, "echo '=== "+section+"'\n")
	_, rest, _ = strings.Cut(rest, "-o 'jsonpath=")
	template, _, found := strings.Cut(rest, "'")
	if !found {
		t.Fatalf("ReadScript asks for no %s", section)
	}
	var data any
	if err := yaml.Unmarshal([]byte(objects), &data); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	p := jsonpath.New(section).AllowMissingKeys(true)
	if err := p.Parse(template); err != nil {
		t.Fatal(err)
	}
	if err := p.Execute(&out, data); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// Whatever kind of Service or Pod answers at a port, it's found, but for one that only answers over UDP.
func TestReadScriptFindsWhatTakesThePorts(t *testing.T) {
	const services = `items:
- {metadata: {namespace: a, name: inside}, spec: {type: ClusterIP, ports: [{port: 80, protocol: TCP}]}, status: {loadBalancer: {}}}
- {metadata: {namespace: a, name: balanced}, spec: {type: LoadBalancer, ports: [{port: 443, protocol: TCP, nodePort: 31443}]}, status: {loadBalancer: {ingress: [{ip: 192.168.122.47}]}}}
- {metadata: {namespace: a, name: given}, spec: {type: ClusterIP, externalIPs: [192.168.122.47], ports: [{port: 53, protocol: UDP}, {port: 80, protocol: TCP}]}, status: {loadBalancer: {}}}
- {metadata: {namespace: a, name: everywhere}, spec: {type: NodePort, ports: [{port: 8080, protocol: TCP, nodePort: 80}]}, status: {loadBalancer: {}}}
- {metadata: {namespace: a, name: vpn}, spec: {type: NodePort, externalIPs: [192.168.122.47], ports: [{port: 443, protocol: UDP, nodePort: 443}]}, status: {loadBalancer: {}}}
`
	const pods = `items:
- {metadata: {namespace: b, name: quiet}, spec: {nodeName: worker-1, containers: [{name: a}]}}
- {metadata: {namespace: b, name: proxy}, spec: {nodeName: worker-1, containers: [{name: a}, {name: b, ports: [{containerPort: 80, hostPort: 80, protocol: TCP}, {containerPort: 9000, protocol: TCP}]}]}}
- {metadata: {namespace: b, name: quic}, spec: {nodeName: cp-1, containers: [{name: a, ports: [{containerPort: 443, hostPort: 443, protocol: UDP}]}]}}
`
	r := parse(t, with(map[string]string{"services": printed(t, "services", services), "host-ports": printed(t, "host-ports", pods)}))
	at := NodeReading{Addresses: []netip.Addr{netip.MustParseAddr("192.168.122.47")}}
	got := r.NodeProblem("worker-1", at)
	for _, want := range []string{"the Service a/balanced on port 443", "the Service a/given on port 80", "the Service a/everywhere on port 80", "the Pod b/proxy on port 80"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %s in %q", want, got)
		}
	}
	for _, not := range []string{"inside", "vpn", "quiet"} {
		if strings.Contains(got, not) {
			t.Errorf("%s in %q", not, got)
		}
	}
	elsewhere := NodeReading{Addresses: []netip.Addr{netip.MustParseAddr("192.168.122.254")}}
	if got := r.NodeProblem("cp-1", elsewhere); got != "Public traffic needs its ports 80 and 443, and it has the Service a/everywhere on port 80 already." {
		t.Errorf("on another node: %q", got)
	}
}

// A new Kubernetes here, or an older Envoy Gateway or cert-manager, needs the two to keep up with each other.
func TestSupportsEveryKubernetesVelrodInstalls(t *testing.T) {
	for _, v := range clusters.KubernetesVersions {
		if semver.Compare("v"+v, "v"+OldestKubernetes) < 0 || semver.Compare("v"+v, "v"+NewestKubernetes) > 0 {
			t.Errorf("Velrod installs Kubernetes %s, and public traffic supports %s to %s", v, OldestKubernetes, NewestKubernetes)
		}
	}
}

func TestValuesAreYAML(t *testing.T) {
	var eg struct {
		Deployment struct {
			Replicas int
			Pod      struct {
				Tolerations               []any
				TopologySpreadConstraints []any
			}
		}
		Certgen struct{ Job struct{ Tolerations []any } }
	}
	for nodes, want := range map[int]int{0: 1, 1: 1, 2: 2, 9: 2} {
		if err := yaml.UnmarshalStrict([]byte("{}"), &eg); err != nil {
			t.Fatal(err)
		}
		if err := yaml.Unmarshal([]byte(EnvoyGatewayValues(nodes)), &eg); err != nil {
			t.Fatal(err)
		}
		if eg.Deployment.Replicas != want || len(eg.Deployment.Pod.Tolerations) != 3 || len(eg.Certgen.Job.Tolerations) != 3 || len(eg.Deployment.Pod.TopologySpreadConstraints) != 1 {
			t.Errorf("for %d nodes: %+v", nodes, eg.Deployment)
		}
	}
	var cm struct {
		Tolerations []any
		Webhook     struct{ Tolerations []any }
		Config      struct{ GatewayAPI struct{ Enabled bool } }
	}
	if err := yaml.Unmarshal([]byte(CertManagerValues), &cm); err != nil {
		t.Fatal(err)
	}
	if len(cm.Tolerations) != 3 || len(cm.Webhook.Tolerations) != 3 || !cm.Config.GatewayAPI.Enabled {
		t.Errorf("cert-manager's values: %+v", cm)
	}
}

func TestStatus(t *testing.T) {
	addresses := []netip.Addr{netip.MustParseAddr("192.168.122.47"), netip.MustParseAddr("203.0.113.7")}
	const status = `"status":{"loadBalancer":{"ingress":[{"ip":"192.168.122.47","ipMode":"VIP"},{"ip":"203.0.113.7","ipMode":"VIP"}]}}}`
	if got := Status(addresses, ""); got != `{`+status {
		t.Errorf("Status = %s", got)
	}
	if got := Status(addresses, "4711"); got != `{"metadata":{"resourceVersion":"4711"},`+status {
		t.Errorf("Status for a version = %s", got)
	}
}

// Every object of Velrod's own says it is, and the Gateway goes before what cleans up after it.
func TestManifest(t *testing.T) {
	var kinds []string
	for doc := range strings.SplitSeq(Manifest, "\n---\n") {
		var o struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Namespace string            `json:"namespace"`
				Labels    map[string]string `json:"labels"`
			} `json:"metadata"`
		}
		if err := yaml.Unmarshal([]byte(doc), &o); err != nil {
			t.Fatal(err)
		}
		kinds = append(kinds, o.Kind)
		if o.Metadata.Labels[AddOnLabel] != "gateway" || o.Kind != "GatewayClass" && o.Metadata.Namespace != Namespace {
			t.Errorf("%s: %+v", o.Kind, o.Metadata)
		}
	}
	if len(kinds) != 11 || kinds[0] != "Gateway" {
		t.Errorf("holds %q", kinds)
	}
}

func TestUsers(t *testing.T) {
	if s := UsersScript(CertManager.Name); !strings.HasPrefix(s, "types='certificates.cert-manager.io certificaterequests.cert-manager.io issuers.cert-manager.io clusterissuers.cert-manager.io' controller=''\n") {
		t.Errorf("script = %q", s)
	}
	if got := ParseUsers("Certificate\tshop\tsite\nClusterIssuer\t\tacme\n"); !slices.Equal(got, []string{"the Certificate shop/site", "the ClusterIssuer acme"}) {
		t.Errorf("users = %q", got)
	}
}

// What it can't read isn't nothing: the caller would delete it.
func TestUsersScriptFailsWhenItCannotTell(t *testing.T) {
	const fake = `set -eo pipefail
k() {
  case "$*" in
    *"get namespaces"*) printf 'shop-production' ;;
    *"get customresourcedefinition challenges"*) ;;
    *"get customresourcedefinition"*) echo there ;;
    *"get gatewayclasses"*'items[?(@.spec.controllerName=="theirs")]'*) printf 'GatewayClass\t\tpublic\n' ;;
    *"get gatewayclasses"*) ;;
    *"get certificates"*) printf 'Certificate\tvelrod-system\ta\nCertificate\tshop-production\tb\nCertificate\ttheirs\tc\nClusterIssuer\t\td\n' ;;
    *) echo "Unable to connect to the server: net/http: request canceled" >&2; return 1 ;;
  esac
}
`
	run := func(types, controller string) (string, error) {
		out, err := exec.CommandContext(t.Context(), "bash", "-c", fake+"types='"+types+"' controller='"+controller+"'\n"+usersScript).Output()
		return string(out), err
	}
	out, err := run("certificates.cert-manager.io challenges.cert-manager.io", "")
	if got := ParseUsers(out); err != nil || !slices.Equal(got, []string{"the Certificate theirs/c", "the ClusterIssuer d"}) {
		t.Errorf("users = %q, %v", got, err)
	}
	if out, err := run("certificates.cert-manager.io issuers.cert-manager.io", ""); err == nil {
		t.Errorf("a type it couldn't read: no error, and %q", out)
	}
	if out, err := run("issuers.cert-manager.io certificates.cert-manager.io", ""); err == nil {
		t.Errorf("a type it couldn't read, before one it could: no error, and %q", out)
	}
	// A Gateway of someone else's needs the controller its class asks for, though nothing of the controller's own types is theirs
	for controller, want := range map[string][]string{"theirs": {"the GatewayClass public"}, "another": nil} {
		if out, err := run("challenges.cert-manager.io", controller); err != nil || !slices.Equal(ParseUsers(out), want) {
			t.Errorf("classes of %s: %q, %v", controller, out, err)
		}
	}
}

// Ports it can't read aren't free.
func TestNodeScriptFailsWhenItCannotTell(t *testing.T) {
	for name, tt := range map[string]struct {
		fake string
		ok   bool
	}{
		"both":  {"ss() { :; }\nip() { echo '[]'; }\n", true},
		"no ss": {"ss() { return 127; }\nip() { echo '[]'; }\n", false},
		"no ip": {"ss() { :; }\nip() { return 127; }\n", false},
	} {
		if err := exec.CommandContext(t.Context(), "bash", "-c", tt.fake+NodeScript).Run(); (err == nil) != tt.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestMissedGatewayAPI(t *testing.T) {
	for name, tt := range map[string]struct {
		started, gateways, listenerSets string
		missed                          bool
	}{
		"started after":            {"2026-12-23T10:00:09Z", "2026-12-23T10:00:00Z", "2026-12-23T10:00:00Z", false},
		"started before":           {"2026-12-01T10:00:00Z", "2026-12-23T10:00:00Z", "2026-12-23T10:00:00Z", true},
		"before ListenerSets came": {"2026-12-20T10:00:00Z", "2026-12-01T10:00:00Z", "2026-12-23T10:00:00Z", true},
		"without cert-manager":     {"", "2026-12-23T10:00:00Z", "2026-12-23T10:00:00Z", false},
		"without the Gateway API":  {"2026-12-01T10:00:00Z", "", "", false},
	} {
		sections := map[string]string{"cert-manager-started": tt.started}
		if tt.gateways != "" {
			sections["gateway-api"], sections["listener-sets"] = "gateways\t\tv1.6.1\t"+tt.gateways, "v1\t"+tt.listenerSets
		}
		if got := parse(t, with(sections)).MissedGatewayAPI(); got != tt.missed {
			t.Errorf("%s: %v", name, got)
		}
	}
}
