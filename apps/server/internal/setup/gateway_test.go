package setup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"golang.org/x/crypto/ssh"
	"sigs.k8s.io/yaml"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
	"github.com/velrod-dev/velrod/apps/server/internal/gateway"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/rollback"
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
	// noService is whether the Service is gone, and others what else uses the add-ons' types
	noService bool
	others    string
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

var (
	fileRe  = regexp.MustCompile(` -f '[^']*/([^/']+)'`)
	patchRe = regexp.MustCompile(`"ip":"([^"]+)"`)
)

// What each manifest holds, by the file it's in, cut down to a few objects
var fakeObjects = map[string][]string{
	"standard-install.json": {"customresourcedefinition.apiextensions.k8s.io/gateways.gateway.networking.k8s.io"},
	"cert-manager.yaml":     {"customresourcedefinition.apiextensions.k8s.io/certificates.cert-manager.io", "deployment.apps/cert-manager"},
	"velrod-crds.json":      {"customresourcedefinition.apiextensions.k8s.io/envoyproxies.gateway.envoyproxy.io"},
	"velrod.yaml":           {"deployment.apps/envoy-gateway"},
}

// objectsIn are those in the files a kubectl command names.
func objectsIn(cmd string) []string {
	var out []string
	for _, m := range fileRe.FindAllStringSubmatch(cmd, -1) {
		out = append(out, fakeObjects[m[1]]...)
	}
	return out
}

func (n gatewayNode) Run(_ context.Context, cmd string, stdin io.Reader) (remote.Output, error) {
	if cmd == "id -u" {
		return remote.Output{Stdout: []byte("0\n")}, nil
	}
	c := n.c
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
	case strings.Contains(cmd, "=== listening"):
		return say("=== listening\n%s\n=== addresses\n"+`[{"ifname":"eth0","addr_info":[{"local":%q}]}]`, c.listening[n.name], n.ip)
	case strings.Contains(cmd, "%{url_effective}"):
		return say("https://github.com/helm/helm/releases/tag/v4.3.3")
	case strings.Contains(cmd, "dpkg --print-architecture"):
		return say("amd64\n")
	case strings.Contains(cmd, "create --dry-run=client"):
		return say("%s\n", strings.Join(objectsIn(cmd), "\n"))
	case strings.Contains(cmd, "apply --server-side"):
		applied := objectsIn(cmd)
		if strings.Contains(cmd, "<<'VELROD'") {
			applied = gatewayObjects
		} else if applied == nil {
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
	case strings.Contains(cmd, "delete --ignore-not-found --wait=false namespace/"):
		if len(c.heldBy) == 0 {
			c.objects = slices.DeleteFunc(c.objects, func(o string) bool { return o == "namespace/"+gateway.Namespace })
		}
	case strings.Contains(cmd, "get --ignore-not-found namespace/"):
		if has("namespace/" + gateway.Namespace) {
			return say("namespace/%s", gateway.Namespace)
		}
	case strings.Contains(cmd, "get pods -o"):
		return say("%s\n", strings.Join(c.heldBy, "\n"))
	case strings.Contains(cmd, "get 'deployment/"):
		return say(`{"metadata":{"generation":1},"spec":{"replicas":2},"status":{"observedGeneration":1,"replicas":2,"updatedReplicas":2,"availableReplicas":2}}`)
	case strings.Contains(cmd, "get daemonset "):
		if !has(gatewayObjects[0]) {
			return remote.Output{ExitCode: 1}, nil
		}
		return say("3")
	case strings.Contains(cmd, "get pods -l gateway.envoyproxy.io/owning-gateway-name=velrod"):
		var out strings.Builder
		for _, name := range c.labels {
			// One from before the last change, on its way out, beside the new one
			fmt.Fprintf(&out, "%s\t2\t2026-12-23T00:00:00Z\tTrue\n%s\t3\t\t%s\n", name, name, map[bool]string{true: "False", false: "True"}[c.broken == name])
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
	case strings.Contains(cmd, "patch service"):
		c.addresses = nil
		for _, m := range patchRe.FindAllStringSubmatch(cmd, -1) {
			c.addresses = append(c.addresses, m[1])
		}
	case strings.Contains(cmd, "get service "+gateway.Workload):
		if c.noService {
			return remote.Output{ExitCode: 1}, nil
		}
		return say("%s", strings.Join(c.addresses, " "))
	case strings.Contains(cmd, "get gateway/velrod"), strings.Contains(cmd, "get issuer/"):
		return say("True\t")
	case strings.Contains(cmd, "%{http_code}"):
		return say("404")
	case strings.Contains(cmd, "for t in $(tr"):
		return say("%s", c.others)
	}
	if stdin != nil {
		_, _ = io.Copy(io.Discard, stdin)
	}
	return remote.Output{}, nil
}

// reading is what ReadScript prints: what someone else put there, and what Velrod has.
func (c *gatewayCluster) reading() string {
	s := map[string]string{
		"version": `{"gitVersion":"v1.37.3"}`, "nodes": "cp-1\tTrue\t\tNoSchedule\nworker-1\tTrue\t\t\nworker-2\tTrue\t\t",
		"proxy-mode": "", "gateway-api": "", "listener-sets": "", "envoy-gateway": "", "cert-manager": "", "cert-manager-controller": "",
		"cert-manager-config": "", "load-balancers": "", "host-ports": "",
	}
	if slices.Contains(c.objects, fakeObjects["standard-install.json"][0]) {
		s["gateway-api"], s["listener-sets"] = "v1.6.1\tgateway", "v1"
	}
	if slices.Contains(c.objects, "deployment.apps/cert-manager") {
		s["cert-manager"], s["cert-manager-controller"] = "certificates.cert-manager.io\tgateway", "velrod-system\tcert-manager\tv1.22.0"
	}
	if slices.Contains(c.objects, "deployment.apps/envoy-gateway") {
		s["envoy-gateway"] = "envoyproxies.gateway.envoyproxy.io\tgateway"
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
	next     func() river.EventKind
}

func newGatewayLab(t *testing.T) *gatewayLab {
	t.Helper()
	quickPolls(t, time.Minute)
	pool := databasetest.NewMigrated(t)
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := createCluster(t, pool, "prod", 2)
	setUpCluster(t, pool, c)
	key := newSigner(t).PublicKey()
	byAddress := map[string]gatewayNode{}
	l := &gatewayLab{pool: pool, inserter: inserter, cluster: c, fake: &gatewayCluster{sections: map[string]string{}, listening: map[string]string{}, fail: map[string]string{}}}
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
	worker, back := NewGatewayWorker(NewStore(pool, nil), cs, keys), NewRollbackWorker(NewStore(pool, nil), cs, keys)
	l.keep = NewKeepWorker(NewStore(pool, nil), cs, keys)
	l.gateways.dial, worker.dial, back.dial, l.keep.dial = dial, dial, dial, dial
	worker.reach = func(context.Context, netip.Addr) error { return nil }
	l.next = work(t, pool, func(workers *river.Workers) {
		river.AddWorker(workers, worker)
		river.AddWorker(workers, back)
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

// start brings public traffic in through the cluster's nodes at the indexes given, and waits for the run.
func (l *gatewayLab) start(t *testing.T, at ...int) Gateway {
	t.Helper()
	var ids []uuid.UUID
	for _, i := range at {
		ids = append(ids, l.cluster.Nodes[i].ID)
	}
	if _, err := l.gateways.Start(t.Context(), l.cluster.ID, ids); err != nil {
		t.Fatal(err)
	}
	if kind := l.next(); kind != river.EventKindJobCompleted {
		t.Fatalf("the run ended as %s", kind)
	}
	return l.get(t)
}

func (l *gatewayLab) turnOff(t *testing.T) rollback.Rollback {
	t.Helper()
	if _, err := l.gateways.StartRollback(t.Context(), l.cluster.ID); err != nil {
		t.Fatal(err)
	}
	if kind := l.next(); kind != river.EventKindJobCompleted {
		t.Fatalf("the rollback ended as %s", kind)
	}
	r, err := rollback.NewStore(l.pool).Latest(t.Context(), l.cluster.ID)
	if err != nil {
		t.Fatal(err)
	}
	return r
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

var everything = slices.Concat([]string{"namespace/velrod-system"}, fakeObjects["standard-install.json"], fakeObjects["cert-manager.yaml"], fakeObjects["velrod-crds.json"], fakeObjects["velrod.yaml"], gatewayObjects)

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestGatewayBringsPublicTrafficIn(t *testing.T) {
	l := newGatewayLab(t)
	if g := l.get(t); g.On || g.Installed || g.Run != nil {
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

	g := l.start(t, 1, 2)
	if !g.On || !g.Installed || g.Outdated || g.Run.Status != RunDone {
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
	l.start(t, 1)
	l.fake.changed = nil
	g := l.start(t, 2)
	if len(g.Nodes) != 1 || g.Nodes[0].ID != l.cluster.Nodes[2].ID || !slices.Equal(l.fake.addresses, []string{"192.168.122.12"}) || !slices.Equal(l.fake.labels, []string{"worker-2"}) {
		t.Errorf("nodes = %+v, addresses = %q, labels = %q", g.Nodes, l.fake.addresses, l.fake.labels)
	}
	// The new node takes traffic before the old one stops
	at := func(part string) int {
		return slices.IndexFunc(l.fake.changed, func(c string) bool { return strings.Contains(c, part) })
	}
	if label, patch, unlabel := at("label node --overwrite"), at("patch service"), at("label node 'worker-1'"); label < 0 || label > patch || patch > unlabel {
		t.Errorf("labelled at %d, given its address at %d, and the old one left at %d", label, patch, unlabel)
	}
	// Nothing to turn off but one of each
	addOns, err := NewStore(l.pool, nil).addOns(t.Context(), l.cluster.ID)
	if err != nil || len(addOns) != 5 {
		t.Errorf("addOns = %+v, %v", addOns, err)
	}
}

// What an older Velrod put there says so, and starting it again updates it, without what the new release dropped.
func TestGatewayUpdatesWhatAnOlderVelrodPutThere(t *testing.T) {
	l := newGatewayLab(t)
	ctx := t.Context()
	l.start(t, 1)
	const dropped = "deployment.apps/envoy-gateway-old"
	if _, err := l.pool.Exec(ctx, `UPDATE gateways SET revision = 'older'`); err != nil {
		t.Fatal(err)
	}
	if _, err := l.pool.Exec(ctx, `UPDATE setup_stages SET changes = jsonb_set(jsonb_set(changes, '{0,value}', '"1.9.0"'), '{0,objects}', changes->0->'objects' || to_jsonb($1::text))
		WHERE stage = 'envoy-gateway'`, dropped); err != nil {
		t.Fatal(err)
	}
	l.fake.objects = append(l.fake.objects, dropped)
	if g := l.get(t); !g.Installed || !g.Outdated {
		t.Errorf("before: %+v", g)
	}
	l.fake.changed = nil
	g := l.start(t, 1)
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
	if !strings.Contains(said, "Updated Envoy Gateway in the cluster to 1.10.1, from 1.9.0.") || !strings.Contains(said, "Put cert-manager 1.22.0 in the cluster: 2 objects.") {
		t.Errorf("changes:\n%s", said)
	}
	// Turning it off takes both releases' objects out
	l.turnOff(t)
	if slices.Contains(l.fake.objects, "deployment.apps/envoy-gateway") {
		t.Errorf("left: %q", l.fake.objects)
	}
}

// A node that died is no reason to wait: that's when its traffic is moved.
func TestGatewayMovesOffANodeThatDied(t *testing.T) {
	l := newGatewayLab(t)
	l.start(t, 1, 2)
	l.fake.broken, l.fake.changed = "worker-2", nil
	g := l.start(t, 1)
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
	if _, err := l.gateways.Start(ctx, l.cluster.ID, nil); !errors.Is(err, ErrNoGatewayNodes) {
		t.Errorf("without nodes: %v", err)
	}
	if _, err := l.gateways.Start(ctx, l.cluster.ID, []uuid.UUID{uuid.New()}); !errors.Is(err, ErrNodeNotFound) {
		t.Errorf("another cluster's node: %v", err)
	}
	if _, err := l.gateways.Start(ctx, uuid.New(), []uuid.UUID{w1}); !errors.Is(err, ErrClusterNotFound) {
		t.Errorf("no such cluster: %v", err)
	}
	if _, err := l.gateways.StartRollback(ctx, l.cluster.ID); !errors.Is(err, ErrNoGateway) {
		t.Errorf("turning off what's off: %v", err)
	}
	blocked := func(want string) {
		t.Helper()
		_, err := l.gateways.Start(ctx, l.cluster.ID, []uuid.UUID{w1})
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
	if _, err := l.gateways.Start(ctx, l.cluster.ID, []uuid.UUID{w1}); !errors.Is(err, scope.ErrOpening) {
		t.Errorf("beside another: %v", err)
	}
	if len(l.fake.changed) > 0 {
		t.Errorf("a refusal changed the cluster: %q", l.fake.changed)
	}
}

func TestGatewayLeavesTheClusterAloneUntilItsNodesCanTakeIt(t *testing.T) {
	l := newGatewayLab(t)
	if _, err := l.gateways.Start(t.Context(), l.cluster.ID, []uuid.UUID{l.cluster.Nodes[1].ID, l.cluster.Nodes[2].ID}); err != nil {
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
	if g := l.start(t, 1, 2); !g.Installed {
		t.Errorf("run = %+v", g.Run)
	}
}

func TestGatewayTurnedOffAfterAFailedRun(t *testing.T) {
	l := newGatewayLab(t)
	l.fake.fail["get 'deployment/envoy-gateway'"] = "not found"
	before := addOnTimeout
	addOnTimeout = 5 * time.Millisecond
	t.Cleanup(func() { addOnTimeout = before })
	g := l.start(t, 1)
	if g.Installed || g.Run.Status != RunFailed || !slices.Contains(l.fake.objects, "deployment.apps/envoy-gateway") {
		t.Errorf("run = %+v, objects = %q", g.Run, l.fake.objects)
	}
	if r := l.turnOff(t); r.Status != rollback.Done {
		t.Errorf("rollback = %+v\n%s", r, l.log(t, "rollback_logs", r.ID))
	}
	if len(l.fake.objects) > 0 {
		t.Errorf("left in the cluster: %q", l.fake.objects)
	}
}

func TestGatewayTurnedOff(t *testing.T) {
	l := newGatewayLab(t)
	l.start(t, 1)
	l.fake.changed = nil
	r := l.turnOff(t)
	if r.Status != rollback.Done || r.Step != rollback.StepGateway {
		t.Fatalf("rollback = %+v\n%s", r, l.log(t, "rollback_logs", r.ID))
	}
	if g := l.get(t); g.On || g.Installed || g.Run != nil || len(g.Nodes) > 0 {
		t.Errorf("after: %+v", g)
	}
	if len(l.fake.objects) > 0 || len(l.fake.labels) > 0 {
		t.Errorf("left: %q, labels %q", l.fake.objects, l.fake.labels)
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
	if c, err := clusters.NewStore(l.pool).Get(t.Context(), l.cluster.ID); err != nil || !c.SetUp || c.Nodes[0].Status != nodes.StatusSetUp {
		t.Errorf("cluster = %+v, %v", c, err)
	}
}

func TestGatewayTurnedOffWithANodeOutOfReach(t *testing.T) {
	l := newGatewayLab(t)
	before := namespaceTimeout
	namespaceTimeout = 5 * time.Millisecond
	t.Cleanup(func() { namespaceTimeout = before })
	l.start(t, 1)
	l.fake.heldBy = []string{"worker-2"}
	r := l.turnOff(t)
	if log := l.log(t, "rollback_logs", r.ID); r.Status != rollback.Done || !strings.Contains(log, "waits for Pods on worker-2") {
		t.Errorf("rollback = %+v\n%s", r, log)
	}
	if g := l.get(t); g.On {
		t.Errorf("after: %+v", g)
	}
}

func TestGatewayKeepsWhatOthersUse(t *testing.T) {
	l := newGatewayLab(t)
	l.start(t, 1)
	l.fake.others = "Certificate shop/site\nClusterIssuer /acme\n"
	r := l.turnOff(t)
	if r.Status != rollback.Done {
		t.Fatalf("rollback = %+v", r)
	}
	for _, o := range []string{"namespace/velrod-system", "deployment.apps/cert-manager"} {
		if !slices.Contains(l.fake.objects, o) {
			t.Errorf("%s went, though something uses it", o)
		}
	}
	if slices.Contains(l.fake.objects, gatewayObjects[0]) {
		t.Error("Velrod's own gateway stayed")
	}
	if log := l.log(t, "rollback_logs", r.ID); !strings.Contains(log, "uses it by now: the Certificate shop/site and the ClusterIssuer acme.") {
		t.Errorf("log:\n%s", log)
	}
}

func TestGatewayUsesSomeoneElsesCertManager(t *testing.T) {
	l := newGatewayLab(t)
	l.fake.sections["cert-manager"] = "certificates.cert-manager.io\t"
	l.fake.sections["cert-manager-controller"] = "cert-manager\tcert-manager\tv1.19.2"
	l.fake.sections["cert-manager-config"] = "--enable-gateway-api"
	if g := l.start(t, 1); !g.Installed {
		t.Fatalf("run = %+v", g.Run)
	}
	if slices.Contains(l.fake.objects, "deployment.apps/cert-manager") {
		t.Error("Velrod put its own beside it")
	}
	l.fake.changed = nil
	l.turnOff(t)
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
		l.start(t, 1)
		l.turnOff(t)
		theirs(l)
		l.start(t, 1)
		l.turnOff(t)
		kept(t, l)
		if len(l.fake.objects) > 0 {
			t.Errorf("Velrod's own stayed: %q", l.fake.objects)
		}
	})
	t.Run("after a restore", func(t *testing.T) {
		l := newGatewayLab(t)
		l.start(t, 1)
		l.turnOff(t)
		theirs(l)
		err := pgx.BeginFunc(t.Context(), l.pool, func(tx pgx.Tx) error {
			if err := loseGateway(t.Context(), tx, l.cluster.ID, time.Now().Add(-time.Hour)); err != nil {
				return err
			}
			return putGatewayBack(t.Context(), tx, l.inserter, l.cluster.ID)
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
			l.start(t, 1)
			held := slices.Clone(l.fake.objects)
			l.fake.objects = nil
			if !on {
				l.fake.objects = slices.Clone(held)
				l.turnOff(t)
				l.fake.objects = slices.Clone(held)
			}
			err := pgx.BeginFunc(ctx, l.pool, func(tx pgx.Tx) error {
				if err := loseGateway(ctx, tx, l.cluster.ID, since); err != nil {
					return err
				}
				return putGatewayBack(ctx, tx, l.inserter, l.cluster.ID)
			})
			if err != nil {
				t.Fatal(err)
			}
			if kind := l.next(); kind != river.EventKindJobCompleted {
				t.Fatalf("putting it back ended as %s", kind)
			}
			if got := l.get(t); got.On != on || on != (len(l.fake.objects) == len(everything)) || !on && len(l.fake.objects) > 0 {
				t.Errorf("after: %+v, objects %q", got, l.fake.objects)
			}
			// Once is enough
			if err := pgx.BeginFunc(ctx, l.pool, func(tx pgx.Tx) error { return putGatewayBack(ctx, tx, l.inserter, l.cluster.ID) }); err != nil {
				t.Fatal(err)
			}
			var queued int
			if err := l.pool.QueryRow(ctx, `SELECT count(*) FROM river.river_job WHERE state = 'available'`).Scan(&queued); err != nil || queued > 0 {
				t.Errorf("%d more queued, %v", queued, err)
			}
		})
	}
	t.Run("from before the backup", func(t *testing.T) {
		l := newGatewayLab(t)
		ctx := t.Context()
		l.start(t, 1)
		err := pgx.BeginFunc(ctx, l.pool, func(tx pgx.Tx) error {
			if err := loseGateway(ctx, tx, l.cluster.ID, time.Now().Add(time.Hour)); err != nil {
				return err
			}
			return putGatewayBack(ctx, tx, l.inserter, l.cluster.ID)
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
	l.start(t, 1, 2)
	l.fake.changed = nil
	keep()
	if len(l.fake.changed) > 0 {
		t.Errorf("changed what was right: %q", l.fake.changed)
	}
	// Made again, a Service has none
	l.fake.addresses = nil
	keep()
	if !slices.Equal(l.fake.addresses, []string{"192.168.122.11", "192.168.122.12"}) {
		t.Errorf("addresses = %q", l.fake.addresses)
	}
	// While it's gone there's nothing to give them to
	l.fake.noService, l.fake.changed = true, nil
	keep()
	if len(l.fake.changed) > 0 {
		t.Errorf("changed %q", l.fake.changed)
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
	l.fake.addresses, l.fake.changed = nil, nil
	keep()
	if len(l.fake.changed) > 0 {
		t.Errorf("changed %q during a run", l.fake.changed)
	}
}

func TestTheOnlyWayInCannotLeave(t *testing.T) {
	l := newGatewayLab(t)
	ctx := t.Context()
	l.start(t, 1)
	store := NewStore(l.pool, l.inserter)
	leave := func(n nodes.Node) error {
		return pgx.BeginFunc(ctx, l.pool, func(tx pgx.Tx) error {
			sc, _, err := scope.LockNode(ctx, tx, n.ID)
			if err != nil {
				return err
			}
			return sc.Leaving(ctx, tx)
		})
	}
	if _, err := store.StartNodeRollback(ctx, l.cluster.Nodes[1].ID); !errors.Is(err, scope.ErrOnlyWayIn) {
		t.Errorf("rolling back the only way in: %v", err)
	}
	if err := leave(l.cluster.Nodes[2]); err != nil {
		t.Errorf("another node: %v", err)
	}
	l.start(t, 1, 2)
	if err := leave(l.cluster.Nodes[1]); err != nil {
		t.Errorf("one of two ways in: %v", err)
	}
	// The other one's removal stopped part way, so it's out of the cluster
	if _, err := l.pool.Exec(ctx, `INSERT INTO rollbacks (cluster_id, node_id, step, status) VALUES ($1, $2, 'setup', 'failed')`, l.cluster.ID, l.cluster.Nodes[2].ID); err != nil {
		t.Fatal(err)
	}
	if err := leave(l.cluster.Nodes[1]); !errors.Is(err, scope.ErrOnlyWayIn) {
		t.Errorf("the only way in that's left: %v", err)
	}
}

// Rolling the cluster's own setup back resets it, and its gateway goes with it.
func TestGatewayGoesWithTheCluster(t *testing.T) {
	if err := (&undoer{}).undo(t.Context(), []recorded{{change: Change{Kind: ChangeAddOn, Name: "cert-manager"}}}); err != nil {
		t.Errorf("undoing an add-on: %v", err)
	}
}

// gatewayObjects are what gateway.yaml holds, as kubectl names them.
func TestGatewayObjectsAreTheManifests(t *testing.T) {
	var held []string
	for doc := range strings.SplitSeq(gateway.Manifest, "\n---\n") {
		var o struct {
			APIVersion string `json:"apiVersion"`
			Kind       string `json:"kind"`
			Metadata   struct {
				Name      string            `json:"name"`
				Namespace string            `json:"namespace"`
				Labels    map[string]string `json:"labels"`
			} `json:"metadata"`
		}
		if err := yaml.Unmarshal([]byte(doc), &o); err != nil {
			t.Fatal(err)
		}
		group, _, _ := strings.Cut(o.APIVersion, "/")
		held = append(held, strings.ToLower(o.Kind)+"."+group+"/"+o.Metadata.Name)
		if o.Metadata.Labels[gateway.AddOnLabel] != "gateway" || o.Kind != "GatewayClass" && o.Metadata.Namespace != gateway.Namespace {
			t.Errorf("%s: %+v", held[len(held)-1], o.Metadata)
		}
	}
	if want := slices.Sorted(slices.Values(gatewayObjects)); !slices.Equal(slices.Sorted(slices.Values(held)), want) {
		t.Errorf("the manifest holds %q\nand gatewayObjects %q", slices.Sorted(slices.Values(held)), want)
	}
}
