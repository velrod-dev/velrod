package setup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
	"github.com/velrod-dev/velrod/apps/server/internal/gateway"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/rollback"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

// gatewayCluster is a fake cluster as the gateway's commands see it, on each of its nodes.
type gatewayCluster struct {
	mu sync.Mutex
	// sections are what ReadScript prints of what someone else put there, and listening what's on a node's ports
	sections  map[string]string
	listening map[string]string
	// objects are those applied, in order, labels the nodes labelled for public traffic, and addresses the Service's
	objects   []string
	labels    []string
	addresses []string
	// broken is a node whose Envoy isn't ready
	broken string
	// given are the addresses the Service was given, each time in one string, and version counts what changed it
	given   []string
	version int
	// blocked are the addresses Velrod's own server can't reach
	blocked []string
	// before runs once before a command that contains the key
	before map[string]func()
	// noService is whether the Service is gone, and others what else uses the add-ons' types
	noService bool
	others    string
	// certManagerStarted is when cert-manager's Pods did
	certManagerStarted string
	// leaving is how many more reads find Velrod's namespace being deleted
	leaving int
	// heldBy are the nodes whose Pods keep Velrod's namespace from going
	heldBy []string
	// fail makes a command that contains the key fail, saying the value
	fail    map[string]string
	changed []string
}

// gatewayNode is a login to one of the fake cluster's nodes.
type gatewayNode struct {
	c    *gatewayCluster
	name string
	ip   string
}

func (n gatewayNode) Close() error { return nil }

func (gatewayNode) Stream(context.Context, string, io.Reader, io.Writer) (remote.Output, error) {
	return remote.Output{}, errors.ErrUnsupported
}

func (n gatewayNode) DialContext(context.Context, string, string) (net.Conn, error) {
	return nil, errors.New("only commands go through here")
}

// gatewayPlane logs in to the fake cluster's control plane, as kube.ControlPlanes does.
type gatewayPlane struct{ c *gatewayCluster }

func (p gatewayPlane) LogIn(ctx context.Context, _ clusters.Cluster) (*remote.RootLogin, error) {
	return remote.NewRootLogin(ctx, gatewayNode{c: p.c, name: "cp-1"}, "root")
}

var (
	fileRe  = regexp.MustCompile(` -f '[^']*/([^/']+)'`)
	patchRe = regexp.MustCompile(`"ip":"([^"]+)"`)
	// versionRe finds the version of the Service a patch is for
	versionRe = regexp.MustCompile(`"resourceVersion":"([^"]+)"`)
)

// What each manifest holds, by the file it's in, cut down to a few objects
var fakeObjects = map[string][]string{
	"standard-install.json": {"customresourcedefinition.apiextensions.k8s.io/gateways.gateway.networking.k8s.io"},
	"cert-manager.yaml":     {"customresourcedefinition.apiextensions.k8s.io/certificates.cert-manager.io", "deployment.apps/cert-manager"},
	"velrod-crds.json":      {"customresourcedefinition.apiextensions.k8s.io/envoyproxies.gateway.envoyproxy.io"},
	"velrod.yaml":           {"deployment.apps/envoy-gateway"},
	"gateway.yaml":          {"gateway.gateway.networking.k8s.io/velrod", "gatewayclass.gateway.networking.k8s.io/velrod", "issuer.cert-manager.io/velrod-public"},
}

// objectsIn are those in the files a kubectl command names.
func objectsIn(cmd string) []string {
	var out []string
	for _, m := range fileRe.FindAllStringSubmatch(cmd, -1) {
		out = append(out, fakeObjects[m[1]]...)
	}
	return out
}

func (c *gatewayCluster) runBefore(cmd string) {
	c.mu.Lock()
	var due []func()
	for part, first := range c.before {
		if strings.Contains(cmd, part) {
			delete(c.before, part)
			due = append(due, first)
		}
	}
	c.mu.Unlock()
	for _, first := range due {
		first()
	}
}

func (n gatewayNode) Run(_ context.Context, cmd string, stdin io.Reader) (remote.Output, error) {
	if cmd == "id -u" {
		return remote.Output{Stdout: []byte("0\n")}, nil
	}
	c := n.c
	c.runBefore(cmd)
	c.mu.Lock()
	defer c.mu.Unlock()
	cmd = unquote(strings.TrimPrefix(cmd, "bash -c "))
	cmd, changing := strings.CutPrefix(cmd, "exec 2>&1\n")
	if changing {
		c.changed = append(c.changed, n.name+": "+cmd)
	}
	for part, says := range c.fail {
		if strings.Contains(cmd, part) {
			return remote.Output{Stdout: []byte(says), ExitCode: 1}, nil
		}
	}
	say := func(format string, args ...any) (remote.Output, error) {
		return remote.Output{Stdout: fmt.Appendf(nil, format, args...)}, nil
	}
	has := func(o string) bool { return slices.Contains(c.objects, o) }
	switch {
	case strings.Contains(cmd, "=== listener-sets"):
		return say("%s", c.reading())
	case strings.Contains(cmd, "for type in $types"):
		return say("%s", c.others)
	case strings.Contains(cmd, "=== listening"):
		return say("=== listening\n%s\n=== addresses\n"+`[{"ifname":"eth0","addr_info":[{"local":%q}]}]`, c.listening[n.name], n.ip)
	case strings.Contains(cmd, "%{url_effective}"):
		return say("https://github.com/helm/helm/releases/tag/v4.3.3")
	case strings.Contains(cmd, "dpkg --print-architecture"):
		return say("amd64\n")
	case strings.Contains(cmd, "create --dry-run=client"):
		return say("%s\n", strings.Join(objectsIn(cmd), "\n"))
	case strings.Contains(cmd, kube.Apply) && c.leaving > 0:
		return remote.Output{Stdout: []byte("Forbidden: it is being terminated"), ExitCode: 1}, nil
	case strings.Contains(cmd, "--dry-run=server"):
		return say("applied\n")
	case strings.Contains(cmd, "apply --server-side"):
		applied := objectsIn(cmd)
		if applied == nil {
			applied = []string{"namespace/" + gateway.Namespace}
		}
		for _, o := range applied {
			if !has(o) {
				c.objects = append(c.objects, o)
			}
		}
		return say("applied\n")
	case strings.Contains(cmd, "delete --ignore-not-found --timeout"):
		c.objects = slices.DeleteFunc(c.objects, func(o string) bool { return strings.Contains(cmd, "'"+o+"'") })
		return say("deleted\n")
	case strings.Contains(cmd, "delete namespace -l velrod.dev/add-on=gateway"):
		if len(c.heldBy) == 0 {
			c.objects = slices.DeleteFunc(c.objects, func(o string) bool { return o == "namespace/"+gateway.Namespace })
		}
	case strings.Contains(cmd, "get namespace -l velrod.dev/add-on=gateway"):
		if has("namespace/" + gateway.Namespace) {
			return say("namespace/%s", gateway.Namespace)
		}
	case strings.Contains(cmd, "get pods -o"):
		return say("%s\n", strings.Join(c.heldBy, "\n"))
	case strings.Contains(cmd, "get pods -l gateway.envoyproxy.io/owning-gateway-name=velrod"):
		var out strings.Builder
		for _, name := range c.labels {
			// One on its way out, beside the one that takes its place
			fmt.Fprintf(&out, "%s\t2026-12-23T00:00:00Z\tTrue\n%s\t\t%s\n", name, name, map[bool]string{true: "False", false: "True"}[c.broken == name])
		}
		return say("%s", out.String())
	case strings.Contains(cmd, "get nodes -l "+gateway.NodeLabel):
		return say("%s", strings.Join(c.labels, " "))
	case strings.Contains(cmd, "label node --overwrite"):
		for name := range strings.FieldsSeq(cmd[strings.Index(cmd, "--overwrite"):]) {
			if name = strings.Trim(name, "'"); strings.HasPrefix(name, "worker") || name == "cp-1" {
				if !slices.Contains(c.labels, name) {
					c.labels = append(c.labels, name)
				}
			}
		}
	case strings.Contains(cmd, "label node -l"):
		c.labels = nil
	case strings.Contains(cmd, "label node '"):
		c.labels = slices.DeleteFunc(c.labels, func(l string) bool { return strings.Contains(cmd, "'"+l+"'") })
	case strings.Contains(cmd, "rollout restart 'deployment/cert-manager'"):
		c.certManagerStarted = "2026-12-23T11:00:00Z"
	case strings.Contains(cmd, "patch service"):
		if m := versionRe.FindStringSubmatch(cmd); m != nil && m[1] != strconv.Itoa(c.version) {
			return remote.Output{Stdout: []byte("Error from server (Conflict): the object has been modified"), ExitCode: 1}, nil
		}
		c.addresses = nil
		c.version++
		for _, m := range patchRe.FindAllStringSubmatch(cmd, -1) {
			c.addresses = append(c.addresses, m[1])
		}
		c.given = append(c.given, strings.Join(c.addresses, " "))
	case strings.Contains(cmd, "get service "+gateway.Workload):
		if c.noService {
			return remote.Output{ExitCode: 1}, nil
		}
		return say("%d\t%s", c.version, strings.Join(c.addresses, " "))
	case strings.Contains(cmd, "get gateway/velrod"), strings.Contains(cmd, "get issuer/"), strings.Contains(cmd, "get certificate/"+gateway.Authority):
		return say("True\t")
	case strings.Contains(cmd, "get secret "+gateway.Authority):
		return say("%s", authority)
	case strings.Contains(cmd, "%{http_code}"):
		if !strings.Contains(cmd, "--noproxy '*'") {
			return say("502")
		}
		return say("404")
	}
	if stdin != nil {
		_, _ = io.Copy(io.Discard, stdin)
	}
	return remote.Output{}, nil
}

// authority is the certificate of the cluster's own authority
const authority = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"

// reading is what ReadScript prints: what someone else put there, and what Velrod has.
func (c *gatewayCluster) reading() string {
	s := map[string]string{
		"version": `{"gitVersion":"v1.37.3"}`, "nodes": "cp-1\tTrue\t\tNoSchedule\nworker-1\tTrue\t\t\nworker-2\tTrue\t\t",
		"proxy-mode": "", "gateway-api": "", "listener-sets": "", "envoy-gateway": "", "cert-manager": "", "cert-manager-controller": "",
		"cert-manager-config": "", "cert-manager-started": c.certManagerStarted, "namespace": "", "services": "", "host-ports": "", "curl": "/usr/bin/curl",
	}
	if slices.Contains(c.objects, "namespace/"+gateway.Namespace) {
		s["namespace"] = "Active\tgateway"
	}
	if slices.Contains(c.objects, fakeObjects["standard-install.json"][0]) {
		s["gateway-api"], s["listener-sets"] = "gateways.gateway.networking.k8s.io\tgateway\tv1.6.1\t2026-12-23T10:00:00Z", "v1\t2026-12-23T10:00:00Z"
	}
	if slices.Contains(c.objects, "deployment.apps/cert-manager") {
		s["cert-manager"], s["cert-manager-controller"] = "certificates.cert-manager.io\tgateway", "velrod-system\tcert-manager\tv1.22.0"
	}
	if slices.Contains(c.objects, "deployment.apps/envoy-gateway") {
		s["envoy-gateway"] = "envoyproxies.gateway.envoyproxy.io\tgateway"
	}
	if c.leaving > 0 {
		c.leaving--
		s["namespace"] = "Terminating\tgateway"
	}
	maps.Copy(s, c.sections)
	var out strings.Builder
	for _, name := range slices.Sorted(maps.Keys(s)) {
		fmt.Fprintf(&out, "=== %s\n%s\n", name, s[name])
	}
	return out.String()
}

// gatewayLab is a cluster that's set up, of a control plane and two workers, with the workers that change its gateway.
type gatewayLab struct {
	pool     *pgxpool.Pool
	inserter *river.Client[pgx.Tx]
	cluster  clusters.Cluster
	fake     *gatewayCluster
	gateways *Gateways
	keep     *KeepWorker
	back     *RollbackWorker
	next     func() river.EventKind
}

func newGatewayLab(t *testing.T) *gatewayLab {
	t.Helper()
	quickPolls(t, time.Minute)
	beforeTimeout := answerTimeout
	answerTimeout = 200 * time.Millisecond
	t.Cleanup(func() { answerTimeout = beforeTimeout })
	pool := databasetest.NewMigrated(t)
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := createCluster(t, pool, "prod", 2)
	setUpCluster(t, pool, c)
	key := newSigner(t).PublicKey()
	byAddress := map[string]gatewayNode{}
	l := &gatewayLab{pool: pool, inserter: inserter, cluster: c, fake: &gatewayCluster{sections: map[string]string{}, listening: map[string]string{}, fail: map[string]string{}, before: map[string]func(){}}}
	for i, n := range c.Nodes {
		if err := nodes.RecordHostKey(t.Context(), pool, n.ID, key); err != nil {
			t.Fatal(err)
		}
		byAddress[n.Address] = gatewayNode{c: l.fake, name: n.Name, ip: fmt.Sprintf("192.168.122.%d", 10+i)}
	}
	signer := newSigner(t)
	keys := signerFunc(func() (ssh.Signer, error) { return signer, nil })
	dial := func(_ context.Context, target remote.Target, _ ssh.Signer, _ ssh.PublicKey) (session, error) {
		return byAddress[target.Address], nil
	}
	cs := clusters.NewStore(pool)
	l.gateways = NewGateways(NewStore(pool, inserter), cs, keys)
	worker := NewGatewayWorker(NewStore(pool, nil), cs, keys)
	l.back, l.keep = NewRollbackWorker(NewStore(pool, nil), cs, keys), NewKeepWorker(NewStore(pool, nil), cs, gatewayPlane{l.fake})
	l.gateways.dial, worker.dial, l.back.dial = dial, dial, dial
	worker.reach = func(_ context.Context, a netip.Addr) error {
		l.fake.mu.Lock()
		defer l.fake.mu.Unlock()
		if !slices.Contains(l.fake.addresses, a.String()) || slices.Contains(l.fake.blocked, a.String()) {
			return errors.New("i/o timeout")
		}
		return nil
	}
	l.next = work(t, pool, func(workers *river.Workers) {
		river.AddWorker(workers, worker)
		river.AddWorker(workers, l.back)
	})
	return l
}

func (l *gatewayLab) get(t *testing.T) Gateway {
	t.Helper()
	g, err := l.gateways.Get(t.Context(), l.cluster.ID)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// change has public traffic come in through the cluster's nodes at the indexes given, or with none, turns it off, and
// waits for the run.
func (l *gatewayLab) change(t *testing.T, at ...int) Gateway {
	t.Helper()
	var ids []uuid.UUID
	for _, i := range at {
		ids = append(ids, l.cluster.Nodes[i].ID)
	}
	if err := l.gateways.Change(t.Context(), l.cluster.ID, ids); err != nil {
		t.Fatal(err)
	}
	if kind := l.next(); kind != river.EventKindJobCompleted {
		t.Fatalf("the run ended as %s", kind)
	}
	return l.get(t)
}

// log is what the run or rollback logged, in one string.
func (l *gatewayLab) log(t *testing.T, table string, id uuid.UUID) string {
	t.Helper()
	rows, _ := l.pool.Query(t.Context(), `SELECT level || ' ' || message FROM `+table+` WHERE run_id = $1 ORDER BY id`, id)
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(lines, "\n")
}

var everything = slices.Concat([]string{"namespace/velrod-system"}, fakeObjects["standard-install.json"], fakeObjects["cert-manager.yaml"], fakeObjects["velrod-crds.json"], fakeObjects["velrod.yaml"], fakeObjects["gateway.yaml"])

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestGatewayBringsPublicTrafficIn(t *testing.T) {
	l := newGatewayLab(t)
	if g := l.get(t); g.Installed || g.Run != nil || len(g.Nodes) > 0 {
		t.Errorf("before: %+v", g)
	}
	plan, err := l.gateways.Plan(t.Context(), l.cluster.ID)
	if err != nil {
		t.Fatal(err)
	}
	var suggested []string
	for _, n := range plan.Nodes {
		if n.Suggested {
			suggested = append(suggested, n.Name)
		}
	}
	if !slices.Equal(suggested, []string{"worker-1", "worker-2"}) || len(plan.Problems) > 0 || len(plan.Installs) != 3 {
		t.Errorf("plan = %+v", plan)
	}
	if len(l.fake.changed) > 0 {
		t.Errorf("planning changed the cluster: %q", l.fake.changed)
	}

	g := l.change(t, 1, 2)
	// Its domains can go in at once, and their private certificates be trusted
	var recorded string
	var due bool
	if err := l.pool.QueryRow(t.Context(), `SELECT coalesce(authority, ''), domains_due_at <= now() FROM gateways`).Scan(&recorded, &due); err != nil || recorded != authority || !due {
		t.Errorf("authority %q, due %v, %v", recorded, due, err)
	}
	if !g.Installed || g.Outdated || g.Run.Status != RunDone {
		t.Errorf("after: %+v\n%s", g, l.log(t, "setup_logs", g.Run.ID))
	}
	if len(g.Nodes) != 2 || g.Nodes[0].Addresses[0].String() != "192.168.122.11" {
		t.Errorf("nodes = %+v", g.Nodes)
	}
	if !slices.Equal(l.fake.objects, everything) {
		t.Errorf("objects = %q", l.fake.objects)
	}
	if !slices.Equal(l.fake.addresses, []string{"192.168.122.11", "192.168.122.12"}) || !slices.Equal(l.fake.labels, []string{"worker-1", "worker-2"}) {
		t.Errorf("addresses = %q, labels = %q", l.fake.addresses, l.fake.labels)
	}
	// Each node's own stage, and the control plane's in order
	var ran []string
	for _, n := range g.Run.Nodes {
		for _, st := range n.Stages {
			ran = append(ran, st.ID+":"+string(st.Status))
		}
	}
	if want := []string{"gateway-api:done", "cert-manager:done", "envoy-gateway:done", "gateway:done", "ports:done", "ports:done"}; !slices.Equal(ran, want) {
		t.Errorf("stages = %q", ran)
	}
	// It says nothing of the nodes' own setup
	c, err := clusters.NewStore(l.pool).Get(t.Context(), l.cluster.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range c.Nodes {
		if n.Status != nodes.StatusSetUp {
			t.Errorf("%s is %s", n.Name, n.Status)
		}
	}
	if c.Activity.Kind != "gateway" || c.Activity.Status != "done" {
		t.Errorf("activity = %+v", c.Activity)
	}
}

func TestGatewayMovesToOtherNodes(t *testing.T) {
	l := newGatewayLab(t)
	l.change(t, 1)
	l.fake.changed, l.fake.given = nil, nil
	g := l.change(t, 2)
	if len(g.Nodes) != 1 || g.Nodes[0].ID != l.cluster.Nodes[2].ID || !slices.Equal(l.fake.addresses, []string{"192.168.122.12"}) || !slices.Equal(l.fake.labels, []string{"worker-2"}) {
		t.Errorf("nodes = %+v, addresses = %q, labels = %q", g.Nodes, l.fake.addresses, l.fake.labels)
	}
	// The old one stops once the new one takes traffic, and not before
	if want := []string{"192.168.122.12 192.168.122.11", "192.168.122.12"}; !slices.Equal(l.fake.given, want) {
		t.Errorf("gave the Service %q, want %q", l.fake.given, want)
	}
	at := func(part string) int {
		return slices.IndexFunc(l.fake.changed, func(c string) bool { return strings.Contains(c, part) })
	}
	if label, patch, unlabel := at("label node --overwrite"), at("patch service"), at("label node 'worker-1'"); label < 0 || label > patch || patch > unlabel {
		t.Errorf("labelled at %d, given its address at %d, and the old one left at %d", label, patch, unlabel)
	}
	// Nothing to turn off but one of each
	put, err := NewStore(l.pool, nil).addOns(t.Context(), l.cluster.ID)
	if err != nil || len(put) != 4 {
		t.Errorf("addOns = %+v, %v", put, err)
	}
}

// What an older Velrod put there says so, and starting it again updates it, without what the new release dropped.
func TestGatewayUpdatesWhatAnOlderVelrodPutThere(t *testing.T) {
	l := newGatewayLab(t)
	ctx := t.Context()
	l.change(t, 1)
	const dropped = "deployment.apps/envoy-gateway-old"
	if _, err := l.pool.Exec(ctx, `UPDATE gateways SET revision = 'older'`); err != nil {
		t.Fatal(err)
	}
	store := NewStore(l.pool, nil)
	put, err := store.addOns(ctx, l.cluster.ID)
	if err != nil {
		t.Fatal(err)
	}
	put[2].Version, put[2].Objects = "1.9.0", append(put[2].Objects, dropped)
	if err := store.recordAddOns(ctx, l.cluster.ID, put); err != nil {
		t.Fatal(err)
	}
	l.fake.objects = append(l.fake.objects, dropped)
	if g := l.get(t); !g.Installed || !g.Outdated {
		t.Errorf("before: %+v", g)
	}
	l.fake.changed = nil
	g := l.change(t, 1)
	if g.Outdated || !g.Installed {
		t.Errorf("after: %+v", g)
	}
	if !slices.ContainsFunc(l.fake.changed, func(c string) bool { return strings.Contains(c, "delete --ignore-not-found '"+dropped+"'") }) {
		t.Errorf("kept what the release dropped: %q", l.fake.changed)
	}
	var said string
	for _, n := range g.Run.Nodes {
		for _, st := range n.Stages {
			for _, c := range st.Changes {
				said += c.Summary() + "\n"
			}
		}
	}
	if !strings.Contains(said, "Updated Envoy Gateway in the cluster to 1.10.1, from 1.9.0.") || !strings.Contains(said, "Put cert-manager 1.22.0 in the cluster.") {
		t.Errorf("changes:\n%s", said)
	}
	// Turning it off takes both releases' objects out, as a restore may have brought the older one's back
	if l.change(t); len(l.fake.objects) > 0 {
		t.Errorf("left: %q", l.fake.objects)
	}
}

// A node that died is no reason to wait: that's when its traffic is moved.
func TestGatewayMovesOffANodeThatDied(t *testing.T) {
	l := newGatewayLab(t)
	l.change(t, 1, 2)
	l.fake.broken, l.fake.changed = "worker-2", nil
	g := l.change(t, 1)
	if !g.Installed || g.Run.Status != RunDone || !slices.Equal(l.fake.labels, []string{"worker-1"}) || !slices.Equal(l.fake.addresses, []string{"192.168.122.11"}) {
		t.Errorf("run = %+v, labels = %q, addresses = %q", g.Run, l.fake.labels, l.fake.addresses)
	}
	// It left before Velrod waited for the others
	if i := slices.IndexFunc(l.fake.changed, func(c string) bool { return strings.Contains(c, "label node") }); i < 0 || !strings.Contains(l.fake.changed[i], "'worker-2' velrod.dev/gateway-") {
		t.Errorf("changed %q", l.fake.changed)
	}
}

func TestGatewayRefusals(t *testing.T) {
	l := newGatewayLab(t)
	ctx := t.Context()
	w1 := l.cluster.Nodes[1].ID
	if err := l.gateways.Change(ctx, l.cluster.ID, nil); !errors.Is(err, ErrNoGateway) {
		t.Errorf("turning off what never came in: %v", err)
	}
	if err := l.gateways.Change(ctx, l.cluster.ID, []uuid.UUID{uuid.New()}); !errors.Is(err, ErrNodeNotFound) {
		t.Errorf("another cluster's node: %v", err)
	}
	if err := l.gateways.Change(ctx, uuid.New(), []uuid.UUID{w1}); !errors.Is(err, ErrClusterNotFound) {
		t.Errorf("no such cluster: %v", err)
	}
	blocked := func(want string) {
		t.Helper()
		err := l.gateways.Change(ctx, l.cluster.ID, []uuid.UUID{w1})
		if b, ok := errors.AsType[*GatewayBlockedError](err); !ok || !strings.Contains(b.Error(), want) {
			t.Errorf("err = %v, want one with %q", err, want)
		}
	}
	l.fake.listening["worker-1"] = `LISTEN 0 511 0.0.0.0:80 0.0.0.0:* users:(("nginx",pid=1,fd=6))`
	blocked("Public traffic can't come in through worker-1. Public traffic needs its ports 80 and 443, and it has nginx on port 80 already.")
	delete(l.fake.listening, "worker-1")
	l.fake.sections["proxy-mode"] = "ipvs"
	blocked("IPVS")
	delete(l.fake.sections, "proxy-mode")

	// One at a time, and beside nothing else of the cluster's
	if _, err := l.pool.Exec(ctx, `INSERT INTO setup_runs (cluster_id, kind) VALUES ($1, 'gateway')`, l.cluster.ID); err != nil {
		t.Fatal(err)
	}
	if err := l.gateways.Change(ctx, l.cluster.ID, []uuid.UUID{w1}); !errors.Is(err, scope.ErrChangingGateway) {
		t.Errorf("beside another: %v", err)
	}
	if len(l.fake.changed) > 0 {
		t.Errorf("a refusal changed the cluster: %q", l.fake.changed)
	}
}

func TestGatewayLeavesTheClusterAloneUntilItsNodesCanTakeIt(t *testing.T) {
	l := newGatewayLab(t)
	if err := l.gateways.Change(t.Context(), l.cluster.ID, []uuid.UUID{l.cluster.Nodes[1].ID, l.cluster.Nodes[2].ID}); err != nil {
		t.Fatal(err)
	}
	l.fake.mu.Lock()
	l.fake.listening["worker-2"] = `LISTEN 0 511 0.0.0.0:443 0.0.0.0:* users:(("caddy",pid=1,fd=6))`
	l.fake.mu.Unlock()
	l.next()
	g := l.get(t)
	if g.Installed || g.Run.Status != RunFailed || !strings.Contains(g.Run.Error, "worker-2") {
		t.Errorf("run = %+v", g.Run)
	}
	if len(l.fake.objects) > 0 {
		t.Errorf("objects = %q", l.fake.objects)
	}
	// Once it can, another run gets through
	delete(l.fake.listening, "worker-2")
	if g := l.change(t, 1, 2); !g.Installed {
		t.Errorf("run = %+v", g.Run)
	}
}

func TestGatewayTurnedOffAfterAFailedRun(t *testing.T) {
	l := newGatewayLab(t)
	l.fake.fail["rollout status 'deployment/envoy-gateway'"] = "Waiting for deployment...\nerror: timed out waiting for the condition"
	g := l.change(t, 1)
	if g.Installed || g.Run.Status != RunFailed || !slices.Contains(l.fake.objects, "deployment.apps/envoy-gateway") {
		t.Errorf("run = %+v, objects = %q", g.Run, l.fake.objects)
	}
	if log := l.log(t, "setup_logs", g.Run.ID); !strings.Contains(log, "Envoy Gateway wasn't ready in time: timed out waiting for the condition; kubectl -n velrod-system describe deployment/envoy-gateway") {
		t.Errorf("log:\n%s", log)
	}
	if g := l.change(t); g.Run.Status != RunDone {
		t.Errorf("turned off: %+v\n%s", g, l.log(t, "setup_logs", g.Run.ID))
	}
	if len(l.fake.objects) > 0 {
		t.Errorf("left in the cluster: %q", l.fake.objects)
	}
}

func TestGatewayTurnedOff(t *testing.T) {
	l := newGatewayLab(t)
	l.change(t, 1)
	if _, err := l.pool.Exec(t.Context(), `WITH p AS (INSERT INTO projects (name) VALUES ('Shop') RETURNING id),
			e AS (INSERT INTO environments (project_id, name, cluster_id, namespace) SELECT id, 'production', $1, 'shop-production' FROM p RETURNING id),
			s AS (INSERT INTO services (project_id, name, hostname) SELECT id, 'web', 'web' FROM p RETURNING id),
			st AS (INSERT INTO service_settings (service_id, environment_id, settings) SELECT s.id, e.id, '{}' FROM s, e RETURNING service_id, environment_id)
		INSERT INTO domains (service_id, environment_id, hostname, certificate, state) SELECT service_id, environment_id, 'shop.test', 'private', '{"certified": true, "routed": true}' FROM st`,
		l.cluster.ID); err != nil {
		t.Fatal(err)
	}
	l.fake.changed = nil
	g := l.change(t)
	if g.Installed || len(g.Nodes) > 0 || g.Run.Status != RunDone {
		t.Fatalf("after: %+v\n%s", g, l.log(t, "setup_logs", g.Run.ID))
	}
	if len(l.fake.objects) > 0 || len(l.fake.labels) > 0 {
		t.Errorf("left: %q, labels %q", l.fake.objects, l.fake.labels)
	}
	// What was read of a domain before says nothing of it any more
	var known bool
	if err := l.pool.QueryRow(t.Context(), `SELECT state IS NOT NULL FROM domains`).Scan(&known); err != nil || known {
		t.Errorf("still has how its domain was: %v, %v", known, err)
	}
	// Its domains go before what they're made with, wherever they are
	if i := slices.IndexFunc(l.fake.changed, func(c string) bool { return strings.Contains(c, "-l velrod.dev/domain") }); i != 0 {
		t.Errorf("its domains were change %d of %q", i, l.fake.changed)
	}
	// The last put there goes first, while what cleans up after it is there
	var deleted []string
	for _, c := range l.fake.changed {
		if strings.Contains(c, "delete --ignore-not-found") {
			deleted = append(deleted, c)
		}
	}
	for i, first := range []string{"gateway.gateway.networking.k8s.io/velrod", "envoy-gateway", "cert-manager", "gateways.gateway.networking.k8s.io"} {
		if i >= len(deleted) || !strings.Contains(deleted[i], first) {
			t.Fatalf("deleted %q", deleted)
		}
	}
	// The cluster's own setup stays
	if c, err := clusters.NewStore(l.pool).Get(t.Context(), l.cluster.ID); err != nil || !c.SetUp || c.Nodes[0].Status != nodes.StatusSetUp || c.Activity.Kind != "gateway-off" {
		t.Errorf("cluster = %+v, %v", c, err)
	}
	// Once is enough, and again changes nothing
	if g := l.change(t); g.Run.Status != RunDone {
		t.Errorf("turned off twice: %+v", g)
	}
}

func TestGatewayTurnedOffWithANodeOutOfReach(t *testing.T) {
	l := newGatewayLab(t)
	before := namespaceTimeout
	namespaceTimeout = 5 * time.Millisecond
	t.Cleanup(func() { namespaceTimeout = before })
	l.change(t, 1)
	l.fake.heldBy = []string{"worker-2"}
	g := l.change(t)
	if log := l.log(t, "setup_logs", g.Run.ID); g.Installed || g.Run.Status != RunDone || !strings.Contains(log, "waits for Pods on worker-2") {
		t.Errorf("after: %+v\n%s", g, log)
	}
}

func TestGatewayKeepsWhatOthersUse(t *testing.T) {
	l := newGatewayLab(t)
	l.change(t, 1)
	l.fake.others = "Certificate\tshop\tsite\nClusterIssuer\t\tacme\n"
	g := l.change(t)
	if g.Installed || g.Run.Status != RunDone {
		t.Fatalf("after: %+v", g)
	}
	for _, o := range []string{"namespace/velrod-system", "deployment.apps/cert-manager"} {
		if !slices.Contains(l.fake.objects, o) {
			t.Errorf("%s went, though something uses it", o)
		}
	}
	if slices.Contains(l.fake.objects, fakeObjects["gateway.yaml"][0]) {
		t.Error("Velrod's own gateway stayed")
	}
	if log := l.log(t, "setup_logs", g.Run.ID); !strings.Contains(log, "uses it by now: the Certificate shop/site and the ClusterIssuer acme.") {
		t.Errorf("log:\n%s", log)
	}
}

func TestGatewayUsesSomeoneElsesCertManager(t *testing.T) {
	l := newGatewayLab(t)
	l.fake.sections["cert-manager"] = "certificates.cert-manager.io\t"
	l.fake.sections["cert-manager-controller"] = "cert-manager\tcert-manager\tv1.19.2"
	l.fake.sections["cert-manager-config"] = "--enable-gateway-api"
	l.fake.certManagerStarted = "2026-12-01T10:00:00Z"
	if g := l.change(t, 1); !g.Installed {
		t.Fatalf("run = %+v", g.Run)
	}
	if slices.Contains(l.fake.objects, "deployment.apps/cert-manager") {
		t.Error("Velrod put its own beside it")
	}
	restarts := func() (n int) {
		for _, c := range l.fake.changed {
			if strings.Contains(c, "-n 'cert-manager' rollout restart 'deployment/cert-manager'") {
				n++
			}
		}
		return n
	}
	if n := restarts(); n != 1 {
		t.Errorf("restarted %d times, though it started before the Gateway API was there", n)
	}
	if l.change(t, 1, 2); restarts() != 1 {
		t.Error("restarted again, though it has seen the Gateway API")
	}
	l.fake.changed = nil
	l.change(t)
	for _, c := range l.fake.changed {
		if strings.Contains(c, "delete") && strings.Contains(c, "deployment.apps/cert-manager") {
			t.Errorf("deleted someone else's: %s", c)
		}
	}
}

// Someone puts their own cert-manager there once Velrod's is gone. Its objects have the names Velrod's had, and they're
// never Velrod's to delete, whether public traffic is turned on and off again, or a restore has Velrod delete its own.
func TestGatewayNeverDeletesWhatSomeoneElsePutThereSince(t *testing.T) {
	theirs := func(l *gatewayLab) {
		l.fake.sections["cert-manager"] = "certificates.cert-manager.io\t"
		l.fake.sections["cert-manager-controller"] = "cert-manager\tcert-manager\tv1.21.4"
		l.fake.sections["cert-manager-config"] = "--enable-gateway-api"
		l.fake.changed = nil
	}
	kept := func(t *testing.T, l *gatewayLab) {
		t.Helper()
		for _, c := range l.fake.changed {
			if strings.Contains(c, "delete") && strings.Contains(c, "cert-manager.io'") && !strings.Contains(c, "issuer.cert-manager.io/velrod") {
				t.Errorf("deleted someone else's: %s", c)
			}
		}
	}
	t.Run("on and off again", func(t *testing.T) {
		l := newGatewayLab(t)
		l.change(t, 1)
		l.change(t)
		theirs(l)
		l.change(t, 1)
		l.change(t)
		kept(t, l)
		if len(l.fake.objects) > 0 {
			t.Errorf("Velrod's own stayed: %q", l.fake.objects)
		}
	})
	t.Run("after a restore", func(t *testing.T) {
		l := newGatewayLab(t)
		l.change(t, 1)
		l.change(t)
		theirs(l)
		err := pgx.BeginFunc(t.Context(), l.pool, func(tx pgx.Tx) error {
			return putGatewayBack(t.Context(), tx, l.inserter, l.cluster.ID, time.Now().Add(-time.Hour))
		})
		if err != nil {
			t.Fatal(err)
		}
		l.next()
		kept(t, l)
	})
}

// An upgrade rolled back brings the cluster back to before it, whatever happened to its gateway since.
func TestGatewayPutBackAfterARestore(t *testing.T) {
	for name, on := range map[string]bool{"brought in since": true, "turned off since": false} {
		t.Run(name, func(t *testing.T) {
			l := newGatewayLab(t)
			ctx := t.Context()
			since := time.Now().Add(-time.Hour)
			l.change(t, 1)
			held := slices.Clone(l.fake.objects)
			l.fake.objects = nil
			if on {
				// The backup was taken as an earlier one was still being deleted
				l.fake.leaving = 3
			}
			if !on {
				l.fake.objects = slices.Clone(held)
				l.change(t)
				l.fake.objects = slices.Clone(held)
			}
			err := pgx.BeginFunc(ctx, l.pool, func(tx pgx.Tx) error {
				return putGatewayBack(ctx, tx, l.inserter, l.cluster.ID, since)
			})
			if err != nil {
				t.Fatal(err)
			}
			if kind := l.next(); kind != river.EventKindJobCompleted {
				t.Fatalf("putting it back ended as %s", kind)
			}
			if got := l.get(t); got.Installed != on || on != (len(l.fake.objects) == len(everything)) || !on && len(l.fake.objects) > 0 {
				t.Errorf("after: %+v, objects %q", got, l.fake.objects)
			}
		})
	}
	t.Run("from before the backup", func(t *testing.T) {
		l := newGatewayLab(t)
		ctx := t.Context()
		l.change(t, 1)
		err := pgx.BeginFunc(ctx, l.pool, func(tx pgx.Tx) error {
			return putGatewayBack(ctx, tx, l.inserter, l.cluster.ID, time.Now().Add(time.Hour))
		})
		var active int
		if err == nil {
			err = l.pool.QueryRow(ctx, `SELECT count(*) FROM setup_runs WHERE status = 'queued'`).Scan(&active)
		}
		if err != nil || active > 0 {
			t.Errorf("%d runs queued, %v", active, err)
		}
	})
}

func TestGatewayKeepsItsAddresses(t *testing.T) {
	l := newGatewayLab(t)
	ctx := t.Context()
	keep := func() {
		t.Helper()
		if err := l.keep.Work(ctx, nil); err != nil {
			t.Fatal(err)
		}
	}
	l.change(t, 1, 2)
	l.fake.given = nil
	keep()
	if len(l.fake.given) > 0 {
		t.Error("gave it the addresses it had")
	}
	// Made again, a Service has none
	l.fake.addresses = nil
	keep()
	if !slices.Equal(l.fake.addresses, []string{"192.168.122.11", "192.168.122.12"}) {
		t.Errorf("addresses = %q", l.fake.addresses)
	}
	// While it's gone there's nothing to give them to
	l.fake.given, l.fake.noService = nil, true
	keep()
	if len(l.fake.given) > 0 {
		t.Error("gave addresses to a Service that isn't there")
	}
	l.fake.noService = false
	// A node that left takes its address with it
	if _, err := l.pool.Exec(ctx, `DELETE FROM nodes WHERE id = $1`, l.cluster.Nodes[2].ID); err != nil {
		t.Fatal(err)
	}
	keep()
	if !slices.Equal(l.fake.addresses, []string{"192.168.122.11"}) {
		t.Errorf("addresses = %q", l.fake.addresses)
	}
	// Whatever is changing the cluster has it to itself
	if _, err := l.pool.Exec(ctx, `INSERT INTO setup_runs (cluster_id, kind) VALUES ($1, 'gateway')`, l.cluster.ID); err != nil {
		t.Fatal(err)
	}
	l.fake.given, l.fake.addresses = nil, nil
	keep()
	if len(l.fake.given) > 0 {
		t.Error("gave it addresses during a run")
	}
}

// A run may move public traffic while its old addresses are being kept, which mustn't bring them back.
func TestGatewayKeepsNothingAMoveChangedMeanwhile(t *testing.T) {
	for _, before := range []string{"get service", "patch service"} {
		t.Run("before it can "+before, func(t *testing.T) {
			l := newGatewayLab(t)
			l.change(t, 1)
			l.fake.addresses = nil
			moved := false
			l.fake.before[before] = func() {
				moved = true
				l.change(t, 2)
			}
			if err := l.keep.Work(t.Context(), nil); err != nil || !moved || !slices.Equal(l.fake.addresses, []string{"192.168.122.12"}) {
				t.Errorf("addresses = %q, %v, moved %t", l.fake.addresses, err, moved)
			}
		})
	}
	t.Run("part way", func(t *testing.T) {
		l := newGatewayLab(t)
		l.change(t, 1)
		l.fake.addresses, l.fake.given = []string{"192.168.122.12"}, nil
		l.fake.before["get service"] = func() {
			if _, err := l.pool.Exec(t.Context(), `INSERT INTO setup_runs (cluster_id, kind, status) VALUES ($1, 'gateway', 'running')`, l.cluster.ID); err != nil {
				t.Error(err)
			}
		}
		if err := l.keep.Work(t.Context(), nil); err != nil || len(l.fake.given) > 0 {
			t.Errorf("gave it %q, %v", l.fake.given, err)
		}
	})
}

// A move to where nothing gets through leaves public traffic where it does, unless that's gone too.
func TestGatewayStaysWhereItAnswersUntilTheNewNodesDo(t *testing.T) {
	stays := func(t *testing.T, l *gatewayLab, says string) {
		t.Helper()
		g := l.change(t, 2)
		if log := l.log(t, "setup_logs", g.Run.ID); g.Run.Status != RunFailed || !strings.Contains(log, says) {
			t.Errorf("run = %+v\n%s", g.Run, log)
		}
		if !slices.Contains(l.fake.addresses, "192.168.122.11") || !slices.Contains(l.fake.labels, "worker-1") {
			t.Errorf("addresses = %q, labels = %q", l.fake.addresses, l.fake.labels)
		}
		if err := l.keep.Work(t.Context(), nil); err != nil || !slices.Equal(l.fake.addresses, []string{"192.168.122.11"}) {
			t.Errorf("kept %q, %v", l.fake.addresses, err)
		}
	}
	t.Run("not from the control plane", func(t *testing.T) {
		l := newGatewayLab(t)
		l.change(t, 1)
		l.fake.fail["http://192.168.122.12/"] = "000"
		stays(t, l, "doesn't answer at http://192.168.122.12")
	})
	t.Run("not from Velrod's own server", func(t *testing.T) {
		l := newGatewayLab(t)
		l.change(t, 1)
		l.fake.blocked = []string{"192.168.122.12"}
		stays(t, l, "reaches 192.168.122.11 on port 80, where public traffic comes in now, but not 192.168.122.12")
	})
	t.Run("nor where it came in before", func(t *testing.T) {
		l := newGatewayLab(t)
		l.change(t, 1)
		l.fake.blocked = []string{"192.168.122.11", "192.168.122.12"}
		g := l.change(t, 2)
		if log := l.log(t, "setup_logs", g.Run.ID); g.Run.Status != RunDone || !strings.Contains(log, "warning Velrod's own server couldn't reach 192.168.122.12") {
			t.Errorf("run = %+v\n%s", g.Run, log)
		}
	})
	t.Run("one of two", func(t *testing.T) {
		l := newGatewayLab(t)
		l.change(t, 1)
		l.fake.blocked = []string{"192.168.122.12"}
		if g := l.change(t, 1, 2); g.Run.Status != RunDone {
			t.Errorf("run = %+v", g.Run)
		}
	})
}

// A namespace of Velrod's name that someone else made is theirs, and everything in it.
func TestGatewayLeavesSomeoneElsesNamespaceAlone(t *testing.T) {
	l := newGatewayLab(t)
	l.fake.sections["namespace"] = "Active\t"
	err := l.gateways.Change(t.Context(), l.cluster.ID, []uuid.UUID{l.cluster.Nodes[1].ID})
	if blocked, ok := errors.AsType[*GatewayBlockedError](err); !ok || !slices.Equal(blocked.Problems, []string{gateway.NamespaceTaken}) {
		t.Errorf("Change: %v", err)
	}
	// Made since the plan read the cluster
	delete(l.fake.sections, "namespace")
	l.fake.before["=== listening"] = func() {
		l.fake.mu.Lock()
		defer l.fake.mu.Unlock()
		l.fake.sections["namespace"] = "Active\t"
	}
	if g := l.change(t, 1); g.Run.Status != RunFailed || len(l.fake.objects) > 0 || !strings.Contains(l.log(t, "setup_logs", g.Run.ID), gateway.NamespaceTaken) {
		t.Errorf("run = %+v, objects = %q", g.Run, l.fake.objects)
	}
}

func TestGatewayTakesANodeNamedTwiceOnce(t *testing.T) {
	l := newGatewayLab(t)
	if g := l.change(t, 1, 1); g.Run.Status != RunDone || len(g.Nodes) != 1 {
		t.Errorf("after: %+v", g)
	}
}

func TestTheOnlyWayInCannotLeave(t *testing.T) {
	l := newGatewayLab(t)
	ctx := t.Context()
	l.change(t, 1)
	store := NewStore(l.pool, l.inserter)
	leave := func(n nodes.Node) error {
		return pgx.BeginFunc(ctx, l.pool, func(tx pgx.Tx) error {
			sc, _, err := scope.LockNode(ctx, tx, n.ID)
			if err != nil {
				return err
			}
			return LeaveGateway(ctx, tx, sc)
		})
	}
	if _, err := store.StartNodeRollback(ctx, l.cluster.Nodes[1].ID); !errors.Is(err, ErrOnlyWayIn) {
		t.Errorf("rolling back the only way in: %v", err)
	}
	if err := leave(l.cluster.Nodes[2]); err != nil {
		t.Errorf("another node: %v", err)
	}
	l.change(t, 1, 2)
	if err := leave(l.cluster.Nodes[1]); err != nil {
		t.Errorf("one of two ways in: %v", err)
	}
	// It takes traffic until it has left, as when it can't be drained, but it's no way in to count on
	keep := func(want ...string) {
		t.Helper()
		if err := l.keep.Work(ctx, nil); err != nil || !slices.Equal(l.fake.addresses, want) {
			t.Errorf("addresses = %q, %v, want %q", l.fake.addresses, err, want)
		}
	}
	keep("192.168.122.11", "192.168.122.12")
	if err := leave(l.cluster.Nodes[2]); !errors.Is(err, ErrOnlyWayIn) {
		t.Errorf("the only way in that's left: %v", err)
	}
	if g := l.get(t); len(g.Nodes) != 2 {
		t.Errorf("nodes = %+v", g.Nodes)
	}
	// Once its setup is rolled back it's out, though Velrod still has the node
	if _, err := l.pool.Exec(ctx, `INSERT INTO setup_runs (cluster_id, node_id, status) VALUES ($1, $2, 'done')`, l.cluster.ID, l.cluster.Nodes[1].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.StartNodeRollback(ctx, l.cluster.Nodes[1].ID); err != nil {
		t.Fatal(err)
	}
	l.next()
	if r, err := rollback.NewStore(l.pool).LatestNode(ctx, l.cluster.Nodes[1].ID); err != nil || r.Status != rollback.Done {
		t.Fatalf("rollback = %+v, %v", r, err)
	}
	keep("192.168.122.12")
	if g := l.get(t); len(g.Nodes) != 1 || g.Nodes[0].ID != l.cluster.Nodes[2].ID {
		t.Errorf("nodes = %+v", g.Nodes)
	}
}

// A change that fails part way leaves visitors where they got through, until one that works moves them.
func TestGatewayKeepsWhereItComesInThroughAFailedChange(t *testing.T) {
	l := newGatewayLab(t)
	l.change(t, 1)
	keep := func(want string) {
		t.Helper()
		if err := l.keep.Work(t.Context(), nil); err != nil || !slices.Equal(l.fake.addresses, []string{want}) {
			t.Errorf("addresses = %q, %v, want %q", l.fake.addresses, err, want)
		}
	}
	l.fake.fail["rollout status 'deployment/envoy-gateway'"] = "error: timed out waiting for the condition"
	if g := l.change(t, 2); g.Run.Status != RunFailed || !g.Installed || len(g.Nodes) != 1 || g.Nodes[0].ID != l.cluster.Nodes[2].ID {
		t.Fatalf("after: %+v", g)
	}
	keep("192.168.122.11")
	// Neither may leave: one is the only way in there is, the other the only one asked for
	for _, i := range []int{1, 2} {
		if _, err := NewStore(l.pool, l.inserter).StartNodeRollback(t.Context(), l.cluster.Nodes[i].ID); !errors.Is(err, ErrOnlyWayIn) {
			t.Errorf("%s leaving: %v", l.cluster.Nodes[i].Name, err)
		}
	}
	clear(l.fake.fail)
	if g := l.change(t, 2); g.Run.Status != RunDone {
		t.Fatalf("after: %+v", g)
	}
	keep("192.168.122.12")
	// Turned off part way, there's nothing to keep
	l.fake.fail["delete --ignore-not-found --timeout"], l.fake.addresses, l.fake.changed = "the server is currently unable to handle the request", nil, nil
	if g := l.change(t); g.Run.Status != RunFailed || len(g.Nodes) > 0 {
		t.Fatalf("after: %+v", g)
	}
	l.fake.given = nil
	if err := l.keep.Work(t.Context(), nil); err != nil || len(l.fake.given) > 0 {
		t.Errorf("gave it %q, %v", l.fake.addresses, err)
	}
}

// Turning public traffic off works on a cluster whose setup is rolled back part way, and doesn't make it set up again.
func TestGatewayTurnedOffIsNoSetup(t *testing.T) {
	l := newGatewayLab(t)
	l.change(t, 1)
	if _, err := l.pool.Exec(t.Context(), `INSERT INTO rollbacks (cluster_id, step, status) VALUES ($1, 'setup', 'failed')`, l.cluster.ID); err != nil {
		t.Fatal(err)
	}
	if g := l.change(t); g.Run.Status != RunDone {
		t.Fatalf("after: %+v", g)
	}
	if c, err := clusters.NewStore(l.pool).Get(t.Context(), l.cluster.ID); err != nil || c.SetUp {
		t.Errorf("set up: %v, %v", c.SetUp, err)
	}
}

// A connected cluster stays up as Velrod leaves it, without what Velrod put there. What's gone stays gone in the
// records too, should the rest of the rollback fail.
func TestGatewayGoesBeforeVelrodLeavesAConnectedCluster(t *testing.T) {
	l := newGatewayLab(t)
	ctx := t.Context()
	l.change(t, 1)
	known, err := nodes.HostKeys(ctx, l.pool, l.cluster.ID)
	if err != nil {
		t.Fatal(err)
	}
	leave := func() (string, error) {
		return l.back.closeGateway(ctx, l.cluster, newSigner(t), known, func(uuid.UUID, runlog.Level, string) {})
	}
	l.fake.fail["delete --ignore-not-found --timeout"] = "the server is currently unable to handle the request"
	if failure, err := leave(); err != nil || !strings.Contains(failure, "Delete it again to carry on.") {
		t.Errorf("failure = %q, %v", failure, err)
	}
	if g := l.get(t); !g.Installed || len(g.Nodes) != 1 {
		t.Errorf("after it failed: %+v", g)
	}
	clear(l.fake.fail)
	if failure, err := leave(); err != nil || failure != "" || len(l.fake.objects) > 0 {
		t.Errorf("failure = %q, %v, left %q", failure, err, l.fake.objects)
	}
	if g := l.get(t); g.Installed || len(g.Nodes) > 0 {
		t.Errorf("after: %+v", g)
	}
	// What a run that failed left is there too, though nobody got in and it was off before, and turning it off failed as well
	l.change(t, 1)
	l.change(t)
	l.fake.fail["rollout status 'deployment/envoy-gateway'"] = "error: timed out waiting for the condition"
	l.change(t, 1)
	l.fake.fail["delete --ignore-not-found --timeout"] = "the server is currently unable to handle the request"
	l.change(t)
	clear(l.fake.fail)
	if len(l.fake.objects) == 0 {
		t.Fatal("nothing was left to take out")
	}
	if failure, err := leave(); err != nil || failure != "" || len(l.fake.objects) > 0 {
		t.Errorf("failure = %q, %v, left %q", failure, err, l.fake.objects)
	}
	// With none, there's nothing to log in for
	l.fake.changed = nil
	if failure, err := leave(); err != nil || failure != "" || len(l.fake.changed) > 0 {
		t.Errorf("without any: %q, %v, changed %q", failure, err, l.fake.changed)
	}
}

func TestRollbackLeavesTimeForPublicTraffic(t *testing.T) {
	if got, want := (&RollbackWorker{}).Timeout(nil), removalTimeout+drainTimeout+nodeTimeout; got <= want {
		t.Errorf("a rollback has %s, and its parts take up to %s", got, want)
	}
}

// Rolling the cluster's own setup back resets it, and its gateway goes with it.
func TestGatewayGoesWithTheCluster(t *testing.T) {
	for _, kind := range []ChangeKind{ChangeAddOn, ChangeAddOnRemoved} {
		if err := (&undoer{}).undo(t.Context(), []recorded{{change: Change{Kind: kind, Name: "cert-manager"}}}); err != nil {
			t.Errorf("undoing %s: %v", kind, err)
		}
	}
}
