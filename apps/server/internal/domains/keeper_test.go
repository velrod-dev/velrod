package domains

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
	"github.com/velrod-dev/velrod/apps/server/internal/gateway"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

// lab is a cluster that takes public traffic at 203.0.113.7, with a project, shop, on it, and Velrod's records of them.
type lab struct {
	t       *testing.T
	ctx     context.Context
	pool    *pgxpool.Pool
	store   *Store
	keeper  *Keeper
	cluster uuid.UUID
	project uuid.UUID
	env     uuid.UUID
	c       *fake.FakeDynamicClient
	// dns is where each name leads
	dns map[string]string
	// refuse is what the API server says to an apply of the object, by kind and name
	refuse map[string]error
	// connects counts connections to it, and away fails them
	connects int
	away     error
}

func (l *lab) Connect(context.Context, clusters.Cluster, kube.Account) (*kube.Conn, error) {
	l.connects++
	return &kube.Conn{Dynamic: l.c}, l.away
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func newLab(t *testing.T) *lab {
	t.Helper()
	pool := databasetest.NewMigrated(t)
	l := &lab{t: t, pool: pool, store: NewStore(pool), dns: map[string]string{}, refuse: map[string]error{},
		ctx: actor.With(t.Context(), databasetest.Requester(t, pool, "Ada"))}
	l.keeper = NewKeeper(pool, clusters.NewStore(pool), l)
	l.keeper.dns.lookup = func(_ context.Context, name string) ([]netip.Addr, error) {
		if l.dns[name] == "" {
			return nil, &net.DNSError{IsNotFound: true}
		}
		return addrs(l.dns[name]), nil
	}
	l.keeper.dns.probe = func(context.Context, string, netip.Addr) (string, error) { return "", nil }
	cl, err := clusters.NewStore(pool).Create(t.Context(), clusters.New{
		Name: "Lab", KubernetesVersion: "1.37", ContainerRuntime: clusters.RuntimeContainerd, CNI: clusters.CNIFlannel,
		PodNetworkCIDR: "10.244.0.0/16", ServiceCIDR: "10.96.0.0/12", DNSDomain: "cluster.local",
		Nodes: []nodes.New{{Role: nodes.RoleControlPlane, Name: "cp-1", Address: "203.0.113.7", SSHPort: 22, SSHUser: "root"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	l.cluster = cl.ID
	l.exec(`INSERT INTO gateways (cluster_id, revision) VALUES ($1, 'r1')`, cl.ID)
	l.exec(`INSERT INTO gateway_nodes (cluster_id, node_id, addresses, serving) VALUES ($1, $2, '{203.0.113.7}', true)`, cl.ID, cl.Nodes[0].ID)
	l.project, l.env = l.addProject("shop")

	l.c = fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{certificates.GroupVersionResource: "CertificateList",
		listenerSets.GroupVersionResource: "ListenerSetList", httpRoutes.GroupVersionResource: "HTTPRouteList", policies.GroupVersionResource: "NetworkPolicyList",
		challenges: "ChallengeList", secrets: "SecretList"})
	// The fake has no server-side apply of its own: this one keeps the status, as the API server does
	l.c.PrependReactor("patch", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		p := a.(k8stesting.PatchAction)
		o := &unstructured.Unstructured{}
		if err := o.UnmarshalJSON(p.GetPatch()); err != nil {
			t.Error(err)
		}
		if err := l.refuse[o.GetKind()+"/"+o.GetName()]; err != nil {
			return true, nil, err
		}
		if had, err := l.c.Tracker().Get(a.GetResource(), a.GetNamespace(), p.GetName()); err == nil {
			if status, ok := had.(*unstructured.Unstructured).Object["status"]; ok {
				o.Object["status"] = status
			}
			return true, o, l.c.Tracker().Update(a.GetResource(), o, a.GetNamespace())
		}
		return true, o, l.c.Tracker().Create(a.GetResource(), o, a.GetNamespace())
	})
	return l
}

func (l *lab) exec(sql string, args ...any) {
	l.t.Helper()
	if _, err := l.pool.Exec(l.t.Context(), sql, args...); err != nil {
		l.t.Fatal(err)
	}
}

func (l *lab) addProject(name string) (project, env uuid.UUID) {
	l.t.Helper()
	project, env = uuid.New(), uuid.New()
	l.exec(`INSERT INTO projects (id, name) VALUES ($1, $2)`, project, name)
	l.exec(`INSERT INTO environments (id, project_id, name, cluster_id, namespace) VALUES ($1, $2, 'production', $3, $4)`, env, project, l.cluster, name+"-production")
	return project, env
}

// service adds a service listening on 3000 and 9001, live unless told not to be.
func (l *lab) service(project, env uuid.UUID, name string, live bool) uuid.UUID {
	l.t.Helper()
	id := uuid.New()
	const settings = `{"image": "nginx:1", "ports": [{"number": 3000}, {"number": 9001}], "replicas": 1}`
	l.exec(`INSERT INTO services (id, project_id, name, hostname) VALUES ($1, $2, $3, $3)`, id, project, name)
	l.exec(`INSERT INTO service_settings (service_id, environment_id, settings, main_port) VALUES ($1, $2, $3, CASE WHEN $4 THEN 3000 END)`, id, env, settings, live)
	if live {
		l.exec(`INSERT INTO releases (service_id, environment_id, number, status, settings) VALUES ($1, $2, 1, 'live', $3)`, id, env, settings)
	}
	return id
}

func (l *lab) add(service uuid.UUID, n New) Domain {
	l.t.Helper()
	d, err := l.store.Add(l.ctx, service, n)
	if err != nil {
		l.t.Fatal(err)
	}
	return d
}

func (l *lab) get(id uuid.UUID) Domain {
	l.t.Helper()
	d, err := l.store.Get(l.ctx, id)
	if err != nil {
		l.t.Fatal(err)
	}
	return d
}

// keep has the Keeper visit the cluster once, and returns how soon it's due again, 0 for not before a change.
func (l *lab) keep() time.Duration {
	l.t.Helper()
	if err := l.keeper.keep(l.ctx, &visit{cluster: l.cluster}, l.due()); err != nil && l.away == nil {
		l.t.Fatal(err)
	}
	var in time.Duration
	if err := l.pool.QueryRow(l.t.Context(), `SELECT coalesce(domains_due_at - now(), '0') FROM gateways`).Scan(&in); err != nil {
		l.t.Fatal(err)
	}
	return in
}

func (l *lab) due() (due time.Time) {
	l.t.Helper()
	if err := l.pool.QueryRow(l.t.Context(), `SELECT domains_due_at FROM gateways`).Scan(&due); err != nil {
		l.t.Fatal(err)
	}
	return due
}

// have are the domains' objects the cluster has, by kind, namespace and name.
func (l *lab) have() []string {
	l.t.Helper()
	found, err := existing(l.t.Context(), l.c)
	if err != nil {
		l.t.Fatal(err)
	}
	var out []string
	for id := range found {
		out = append(out, id.kind.name+" "+id.namespace+"/"+id.name)
	}
	slices.Sort(out)
	return out
}

func allOf(name, namespace string) []string {
	return []string{"Certificate velrod-system/" + name, "HTTPRoute " + namespace + "/" + name, "HTTPRoute velrod-system/" + name,
		"ListenerSet velrod-system/" + name, "NetworkPolicy " + namespace + "/" + name}
}

// says sets an object's status, as its controller does.
func (l *lab) says(k kind, namespace, name, status string) {
	l.t.Helper()
	o, err := l.c.Tracker().Get(k.GroupVersionResource, namespace, name)
	if err != nil {
		l.t.Fatal(err)
	}
	var s object
	if err := json.Unmarshal([]byte(status), &s); err != nil {
		l.t.Fatal(err)
	}
	u := o.(*unstructured.Unstructured).DeepCopy()
	u.Object["status"] = s
	if err := l.c.Tracker().Update(k.GroupVersionResource, u, namespace); err != nil {
		l.t.Fatal(err)
	}
}

// works has the cluster's controllers say the domain's certificate, listener and route are well.
func (l *lab) works(name, namespace string) {
	l.t.Helper()
	l.says(certificates, gateway.Namespace, name, `{"notAfter": "2027-03-23T12:00:00Z", "conditions": [{"type": "Ready", "status": "True"}]}`)
	l.says(listenerSets, gateway.Namespace, name, `{"listeners": [{"name": "https", "conditions": [{"type": "Programmed", "status": "True"}]}]}`)
	l.says(httpRoutes, namespace, name, `{"parents": [{"conditions": [{"type": "Accepted", "status": "True"}, {"type": "ResolvedRefs", "status": "True"}]}]}`)
}

func TestADomainComesAndGoes(t *testing.T) {
	l := newLab(t)
	web := l.service(l.project, l.env, "web", true)
	d := l.add(web, New{Hostname: "Shop.example.com", Certificate: Public})
	if d.Hostname != "shop.example.com" || d.Status != StatusPending || d.CreatedBy.Name != "Ada" || len(d.Records) != 1 || d.Records[0].Value != "203.0.113.7" {
		t.Errorf("added: %+v", d)
	}
	// Without a record, only its redirect goes in, which tells who asks that they got to the cluster
	if in := l.keep(); in > dnsSoon {
		t.Errorf("due again in %s", in)
	}
	if d = l.get(d.ID); d.Status != StatusNoDNS || slices.Contains(l.have(), "Certificate velrod-system/shop.example.com") {
		t.Errorf("without DNS: %s, %v", d.Status, l.have())
	}
	// Its record is added, and asked about
	l.dns["shop.example.com"] = "203.0.113.7"
	if _, err := l.store.Check(l.ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	if in := l.keep(); in > soonAgain {
		t.Errorf("due again in %s", in)
	}
	if have := l.have(); !slices.Equal(have, allOf("shop.example.com", "shop-production")) {
		t.Errorf("with DNS: %v", have)
	}
	if d = l.get(d.ID); d.Status != StatusPending || !strings.HasPrefix(d.Message, "Getting its certificate.") {
		t.Errorf("with DNS: %s, %s", d.Status, d.Message)
	}
	// Its DNS going for a moment takes nothing out again
	l.dns["shop.example.com"] = ""
	if _, err := l.store.Check(l.ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	l.keep()
	if have := l.have(); !slices.Equal(have, allOf("shop.example.com", "shop-production")) {
		t.Errorf("with DNS gone: %v", have)
	}
	l.dns["shop.example.com"] = "203.0.113.7"
	if _, err := l.store.Check(l.ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	l.works("shop.example.com", "shop-production")
	if in := l.keep(); in < sometimeAgain-time.Second {
		t.Errorf("in step, but due again in %s", in)
	}
	if d = l.get(d.ID); d.Status != StatusReady || d.ExpiresAt == nil || d.ExpiresAt.Year() != 2027 {
		t.Errorf("in step: %+v", d)
	}
	// In step, it's left alone
	l.c.ClearActions()
	l.keep()
	for _, a := range l.c.Actions() {
		if a.GetVerb() != "list" {
			t.Errorf("%s of %s, though nothing changed", a.GetVerb(), a.GetResource().Resource)
		}
	}
	// What someone deletes comes back
	if err := l.c.Tracker().Delete(httpRoutes.GroupVersionResource, "shop-production", "shop.example.com"); err != nil {
		t.Fatal(err)
	}
	if l.keep(); !slices.Equal(l.have(), allOf("shop.example.com", "shop-production")) {
		t.Errorf("after its route was deleted: %v", l.have())
	}

	key := &unstructured.Unstructured{Object: object{"apiVersion": "v1", "kind": "Secret", "metadata": object{"name": "shop.example.com", "namespace": gateway.Namespace}}}
	if err := l.c.Tracker().Create(secrets, key, gateway.Namespace); err != nil {
		t.Fatal(err)
	}
	if err := l.store.Remove(l.ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	if l.keep(); len(l.have()) != 0 {
		t.Errorf("after it was removed: %v", l.have())
	}
	if _, err := l.c.Tracker().Get(secrets, gateway.Namespace, "shop.example.com"); !k8serrors.IsNotFound(err) {
		t.Errorf("its key: %v", err)
	}
	if err := l.store.Remove(l.ctx, d.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("removed again: %v", err)
	}
}

// What a service's deletion or its project's takes with it goes from the cluster, and a name can move to another's.
func TestDomainsGoWithTheirServices(t *testing.T) {
	l := newLab(t)
	web := l.service(l.project, l.env, "web", true)
	d := l.add(web, New{Hostname: "shop.test", Certificate: Private})
	l.keep()
	l.exec(`UPDATE services SET deleting = true`)
	if l.keep(); len(l.have()) != 0 {
		t.Errorf("while its service is deleted: %v", l.have())
	}
	if err := l.store.Remove(l.ctx, d.ID); !errors.Is(err, ErrDeleting) {
		t.Errorf("removed while its service is deleted: %v", err)
	}
	l.exec(`UPDATE services SET deleting = false`)
	l.keep()

	project, env := l.addProject("blog")
	blog := l.service(project, env, "blog", true)
	_, err := l.store.Add(l.ctx, blog, New{Hostname: "shop.test", Certificate: Private})
	if taken, ok := errors.AsType[*TakenError](err); !ok || taken.Service != "web" || taken.Project != "shop" {
		t.Errorf("added to another: %v", err)
	}
	if err := l.store.Remove(l.ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	l.add(blog, New{Hostname: "shop.test", Certificate: Private})
	if l.keep(); !slices.Equal(l.have(), slices.Sorted(slices.Values(allOf("shop.test", "blog-production")))) {
		t.Errorf("moved: %v", l.have())
	}
	set, _ := l.c.Tracker().Get(listenerSets.GroupVersionResource, gateway.Namespace, "shop.test")
	if spec, _ := json.Marshal(set); !strings.Contains(string(spec), `"matchLabels":{"kubernetes.io/metadata.name":"blog-production"}`) {
		t.Errorf("its listener takes routes from others: %s", spec)
	}
}

// One domain the cluster refuses says so, and holds no other up.
func TestOneRefusedHoldsNoOtherUp(t *testing.T) {
	l := newLab(t)
	web := l.service(l.project, l.env, "web", true)
	bad, good := l.add(web, New{Hostname: "bad.test", Certificate: Private}), l.add(web, New{Hostname: "good.test", Certificate: Private})
	l.dns["bad.test"], l.dns["good.test"] = "203.0.113.7", "203.0.113.7"
	l.refuse["ListenerSet/bad.test"] = k8serrors.NewForbidden(schema.GroupResource{Resource: "listenersets"}, "bad.test", errors.New("a policy says no"))
	l.keep()
	l.works("good.test", "shop-production")
	l.keep()
	if d := l.get(bad.ID); d.Status != StatusProblem || !strings.Contains(d.Message, "Kubernetes refused its ListenerSet") || !strings.Contains(d.Message, "a policy says no") {
		t.Errorf("refused: %s, %s", d.Status, d.Message)
	}
	if d := l.get(good.ID); d.Status != StatusReady {
		t.Errorf("the other: %s, %s", d.Status, d.Message)
	}
	// The API server failing for now is no answer: the whole pass is tried again, and says so
	l.refuse = map[string]error{"ListenerSet/bad.test": k8serrors.NewServiceUnavailable("starting")}
	if err := l.keeper.keep(l.ctx, &visit{cluster: l.cluster}, l.due()); err == nil {
		t.Error("no error from a server that's starting")
	}
	if d := l.get(good.ID); d.Status != StatusReady {
		t.Errorf("ready, while it's starting: %s, %s", d.Status, d.Message)
	}
	late := l.add(web, New{Hostname: "late.test", Certificate: Private})
	l.dns["late.test"] = "203.0.113.7"
	if err := l.keeper.keep(l.ctx, &visit{cluster: l.cluster}, l.due()); err == nil {
		t.Error("no error from a server that's starting")
	}
	if d := l.get(late.ID); d.Status != StatusProblem || !strings.Contains(d.Message, "tries again") {
		t.Errorf("waiting, while it's starting: %s, %s", d.Status, d.Message)
	}
}

// Visitors who come by a route the cluster won't move keep the port it leads to on record, and whoever moves them hears of it.
func TestLeadRefused(t *testing.T) {
	l := newLab(t)
	web := l.service(l.project, l.env, "web", true)
	l.add(web, New{Hostname: "shop.test", Certificate: Private})
	l.keep()
	svc := Service{Cluster: l.cluster, Environment: l.env, ID: web}
	l.refuse["HTTPRoute/shop.test"] = k8serrors.NewForbidden(schema.GroupResource{Resource: "httproutes"}, "shop.test", errors.New("a policy says no"))
	err := l.keeper.Lead(l.ctx, l.c, svc, 8080)
	if refused, ok := errors.AsType[*RefusedError](err); !ok || refused.Hostname != "shop.test" || !strings.Contains(refused.Reason, "a policy says no") {
		t.Errorf("a route that isn't moved: %v", err)
	}
	var port int
	if err := l.pool.QueryRow(l.ctx, `SELECT main_port FROM service_settings`).Scan(&port); err != nil || port != 3000 || l.port("shop.test") != 3000 {
		t.Errorf("recorded %d, leads to %d, %v", port, l.port("shop.test"), err)
	}
	// Going back to where it leads takes nothing of the cluster
	if err := l.keeper.Lead(l.ctx, l.c, svc, 3000); err != nil {
		t.Errorf("back: %v", err)
	}
	// Going back takes along those that moved before another was refused, at once
	l.add(web, New{Hostname: "a.test", Certificate: Private})
	l.add(web, New{Hostname: "z.test", Certificate: Private})
	l.keep()
	if err := l.keeper.Lead(l.ctx, l.c, svc, 8080); err == nil || l.port("a.test") != 8080 || l.port("z.test") != 8080 || l.port("shop.test") != 3000 {
		t.Errorf("with one refused of three: %v, at %d, %d and %d", err, l.port("a.test"), l.port("shop.test"), l.port("z.test"))
	}
	if err := l.keeper.Lead(l.ctx, l.c, svc, 3000); err != nil || l.port("a.test") != 3000 || l.port("z.test") != 3000 {
		t.Errorf("back: %v, at %d and %d", err, l.port("a.test"), l.port("z.test"))
	}
	// One the cluster takes no change of, that leads there already, keeps no deploy from going on
	o, err := l.c.Tracker().Get(httpRoutes.GroupVersionResource, "shop-production", "shop.test")
	if err != nil {
		t.Fatal(err)
	}
	older := o.(*unstructured.Unstructured).DeepCopy()
	older.SetAnnotations(map[string]string{hashAnnotation: "an older Velrod's"})
	if err := l.c.Tracker().Update(httpRoutes.GroupVersionResource, older, "shop-production"); err != nil {
		t.Fatal(err)
	}
	if err := l.keeper.Lead(l.ctx, l.c, svc, 3000); err != nil {
		t.Errorf("where it leads already: %v", err)
	}
	// One that isn't there yet has no visitors to lose
	l.refuse = map[string]error{}
	if err := l.keeper.Lead(l.ctx, l.c, svc, 0); err != nil {
		t.Fatal(err)
	}
	l.refuse["HTTPRoute/shop.test"] = k8serrors.NewForbidden(schema.GroupResource{Resource: "httproutes"}, "shop.test", errors.New("a policy says no"))
	if err := l.keeper.Lead(l.ctx, l.c, svc, 8080); err != nil {
		t.Errorf("without a route: %v", err)
	}
}

// What someone changes of a domain's objects is put back, and what else the API server fills in is left.
func TestPutsBackWhatsChanged(t *testing.T) {
	l := newLab(t)
	l.add(l.service(l.project, l.env, "web", true), New{Hostname: "shop.test", Certificate: Private})
	l.keep()
	change := func(do func(rule object)) {
		t.Helper()
		o, err := l.c.Tracker().Get(httpRoutes.GroupVersionResource, "shop-production", "shop.test")
		if err != nil {
			t.Fatal(err)
		}
		u := o.(*unstructured.Unstructured).DeepCopy()
		do(u.Object["spec"].(object)["rules"].([]any)[0].(object))
		if err := l.c.Tracker().Update(httpRoutes.GroupVersionResource, u, "shop-production"); err != nil {
			t.Fatal(err)
		}
		l.c.ClearActions()
		l.keep()
	}
	applied := func() bool {
		return slices.ContainsFunc(l.c.Actions(), func(a k8stesting.Action) bool { return a.GetVerb() == "patch" })
	}
	change(func(rule object) { rule["backendRefs"].([]any)[0].(object)["port"] = int64(1234) })
	if l.port("shop.test") != 3000 || !applied() {
		t.Errorf("leads to %d", l.port("shop.test"))
	}
	change(func(rule object) { rule["matches"] = []any{object{"path": object{"type": "PathPrefix", "value": "/"}}} })
	if applied() {
		t.Error("applied again for a default")
	}
	change(func(rule object) {
		rule["backendRefs"] = append(rule["backendRefs"].([]any), object{"name": "other", "port": int64(80)})
	})
	if !applied() {
		t.Error("left a second backend")
	}
}

// A removed domain's key is deleted however many tries that takes, and never while its name still has a certificate.
func TestKeysAreDeletedInTheEnd(t *testing.T) {
	l := newLab(t)
	web := l.service(l.project, l.env, "web", true)
	d := l.add(web, New{Hostname: "shop.test", Certificate: Private})
	l.keep()
	key := &unstructured.Unstructured{Object: object{"apiVersion": "v1", "kind": "Secret", "metadata": object{"name": "shop.test", "namespace": gateway.Namespace}}}
	if err := l.c.Tracker().Create(secrets, key, gateway.Namespace); err != nil {
		t.Fatal(err)
	}
	there := func() bool {
		_, err := l.c.Tracker().Get(secrets, gateway.Namespace, "shop.test")
		return err == nil
	}
	// With nothing live its route goes, and its certificate stays
	if err := l.keeper.Lead(l.ctx, l.c, Service{Cluster: l.cluster, Environment: l.env, ID: web}, 0); err != nil {
		t.Fatal(err)
	}
	if !there() {
		t.Fatal("deleted the key of a certificate that stays")
	}
	fails := 2
	l.c.PrependReactor("delete", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		// cert-manager would make another for a certificate that's there
		if _, err := l.c.Tracker().Get(certificates.GroupVersionResource, gateway.Namespace, "shop.test"); err == nil {
			t.Error("deleted before its certificate")
		}
		fails--
		return fails >= 0, nil, k8serrors.NewServiceUnavailable("starting")
	})
	if err := l.store.Remove(l.ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := l.keeper.keep(l.ctx, &visit{cluster: l.cluster}, l.due()); err == nil || !there() {
			t.Errorf("no error from a key that couldn't be deleted, there %v", there())
		}
	}
	if l.keep(); there() || len(l.have()) != 0 {
		t.Errorf("its key is there: %v, with %v", there(), l.have())
	}
}

// Names that take long to look up hold up nothing else, and are looked up again rather than said to be anything.
func TestSlowLookupsEnd(t *testing.T) {
	l := newLab(t)
	web := l.service(l.project, l.env, "web", true)
	slow, quick := l.add(web, New{Hostname: "slow.test", Certificate: Private}), l.add(web, New{Hostname: "quick.test", Certificate: Private})
	lookup := l.keeper.dns.lookup
	l.keeper.lookupsFor = 200 * time.Millisecond
	l.keeper.dns.lookup = func(ctx context.Context, name string) ([]netip.Addr, error) {
		if name == "slow.test" {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return lookup(ctx, name)
	}
	l.dns["quick.test"] = "203.0.113.7"
	if in := l.keep(); in > soonAgain || len(l.have()) != 10 {
		t.Errorf("due again in %s, with %v", in, l.have())
	}
	if got := l.get(slow.ID); got.DNS != nil {
		t.Errorf("said of the slow one: %+v", got.DNS)
	}
	if got := l.get(quick.ID); got.DNS == nil || got.DNS.Leads != Here {
		t.Errorf("said of the quick one: %+v", got.DNS)
	}
}

func TestReadsWhyNot(t *testing.T) {
	l := newLab(t)
	web := l.service(l.project, l.env, "web", true)
	d := l.add(web, New{Hostname: "shop.example.com", Certificate: Public})
	l.dns["shop.example.com"] = "203.0.113.7"
	l.keep()
	for _, tc := range []struct {
		name   string
		change func()
		want   Status
		says   string
	}{
		{"its check waits", func() {
			o := &unstructured.Unstructured{Object: object{"apiVersion": "acme.cert-manager.io/v1", "kind": "Challenge", "metadata": object{"name": "c", "namespace": gateway.Namespace},
				"spec": object{"dnsName": "shop.example.com"}, "status": object{"reason": "Waiting for HTTP-01 challenge propagation: dial tcp: lookup shop.example.com: no such host"}}}
			if err := l.c.Tracker().Create(challenges, o, gateway.Namespace); err != nil {
				t.Fatal(err)
			}
		}, StatusPending, "doesn't find its DNS record yet"},
		{"no certificate", func() {
			l.says(certificates, gateway.Namespace, "shop.example.com", `{"conditions": [{"type": "Ready", "status": "False"},
				{"type": "Issuing", "status": "False", "reason": "Failed", "message": "will be retried: order is in \"invalid\" state: 403 no"}]}`)
		}, StatusProblem, "It has no certificate: 403 no. Velrod tries again."},
		{"no route", func() {
			l.works("shop.example.com", "shop-production")
			l.says(httpRoutes, "shop-production", "shop.example.com", `{"parents": [{"conditions": [{"type": "Accepted", "status": "True"}, {"type": "ResolvedRefs", "status": "False", "message": "service web not found"}]}]}`)
		}, StatusProblem, "service web not found."},
		{"another listener", func() {
			l.says(listenerSets, gateway.Namespace, "shop.example.com", `{"listeners": [{"conditions": [{"type": "Conflicted", "status": "True"}, {"type": "Programmed", "status": "False", "message": "hostname conflict"}]}]}`)
		}, StatusProblem, "Something else in the cluster listens for it: hostname conflict."},
		{"well again, as it's renewed", func() {
			l.works("shop.example.com", "shop-production")
			l.says(certificates, gateway.Namespace, "shop.example.com", `{"conditions": [{"type": "Ready", "status": "True"}, {"type": "Issuing", "status": "True"}]}`)
		}, StatusReady, ""},
	} {
		tc.change()
		l.keep()
		if got := l.get(d.ID); got.Status != tc.want || !strings.Contains(got.Message, tc.says) {
			t.Errorf("%s: %s, %s", tc.name, got.Status, got.Message)
		}
	}
}

// port is what the domain's route leads to, 0 without one.
func (l *lab) port(name string) int {
	l.t.Helper()
	o, err := l.c.Tracker().Get(httpRoutes.GroupVersionResource, "shop-production", name)
	if err != nil {
		return 0
	}
	var route struct {
		Spec struct {
			Rules []struct {
				BackendRefs []struct {
					Port int `json:"port"`
				} `json:"backendRefs"`
			} `json:"rules"`
		} `json:"spec"`
	}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(o.(*unstructured.Unstructured).Object, &route); err != nil {
		l.t.Fatal(err)
	}
	return route.Spec.Rules[0].BackendRefs[0].Port
}

func TestLead(t *testing.T) {
	l := newLab(t)
	web := l.service(l.project, l.env, "web", false)
	d := l.add(web, New{Hostname: "shop.test", Certificate: Private})
	l.add(web, New{Hostname: "admin.test", Certificate: Private, Port: 9001})
	l.keep()
	if l.port("shop.test") != 0 || l.port("admin.test") != 0 {
		t.Errorf("before a release is live: %v", l.have())
	}
	svc := Service{Cluster: l.cluster, Environment: l.env, ID: web}
	lead := func(port int) {
		t.Helper()
		if err := l.keeper.Lead(l.ctx, l.c, svc, port); err != nil {
			t.Fatal(err)
		}
	}
	if lead(3000); l.port("shop.test") != 3000 || l.port("admin.test") != 9001 {
		t.Errorf("at 3000: %d, %d", l.port("shop.test"), l.port("admin.test"))
	}
	if lead(8080); l.port("shop.test") != 8080 || l.port("admin.test") != 9001 {
		t.Errorf("at 8080: %d, %d", l.port("shop.test"), l.port("admin.test"))
	}
	// The next look says how they are then
	if time.Until(l.due()) > 0 {
		t.Error("not due once they lead elsewhere")
	}
	// A cluster that doesn't take it has it tried again
	l.refuse["HTTPRoute/shop.test"] = k8serrors.NewServiceUnavailable("starting")
	if err := l.keeper.Lead(l.ctx, l.c, svc, 8081); err == nil {
		t.Error("no error from a server that's starting")
	}
	l.refuse = map[string]error{}
	if lead(8081); l.port("shop.test") != 8081 {
		t.Errorf("tried again: %d", l.port("shop.test"))
	}
	if lead(0); l.port("shop.test") != 0 || l.port("admin.test") != 0 {
		t.Errorf("with nothing live: %v", l.have())
	}
	// What's deleted without a connection of its own is left to the next look
	lead(3000)
	if err := LeadNowhere(l.ctx, l.pool, svc); err != nil {
		t.Fatal(err)
	}
	if l.keep(); l.port("shop.test") != 0 {
		t.Errorf("once nothing of it runs: %v", l.have())
	}
	// With no public traffic it's only recorded, for once there is
	l.exec(`UPDATE gateways SET revision = NULL`)
	lead(3000)
	l.exec(`UPDATE gateways SET revision = 'r1'`)
	if l.keep(); l.port("shop.test") != 3000 {
		t.Errorf("once it's back on: %d", l.port("shop.test"))
	}
	if _, err := l.store.SetPort(l.ctx, d.ID, 1234); err == nil {
		t.Error("led to a port its service doesn't listen on")
	}
	if _, err := l.store.SetPort(l.ctx, d.ID, 9001); err != nil {
		t.Fatal(err)
	}
	if l.keep(); l.port("shop.test") != 9001 {
		t.Errorf("led to 9001: %d", l.port("shop.test"))
	}
}

func TestKeepWaits(t *testing.T) {
	l := newLab(t)
	web := l.service(l.project, l.env, "web", true)
	d := l.add(web, New{Hostname: "shop.test", Certificate: Private})
	l.away = &kube.LoginError{Reason: "Velrod couldn't log in to cp-1."}
	if in := l.keep(); in < afterFailure-time.Second || in > afterFailure {
		t.Errorf("out of reach, due again in %s", in)
	}
	if got := l.get(d.ID); got.Status != StatusProblem && got.Status != StatusNoDNS || got.Status == StatusProblem && !strings.Contains(got.Message, "couldn't log in to cp-1") {
		t.Errorf("out of reach: %s, %s", got.Status, got.Message)
	}
	// What's removed there meanwhile is tried until it's gone, and then nothing's left to come back for
	if err := l.store.Remove(l.ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	if in := l.keep(); in < afterFailure-time.Second || in > afterFailure {
		t.Errorf("out of reach with a name to take out, due again in %s", in)
	}
	l.away = nil
	if in := l.keep(); in != 0 {
		t.Errorf("with no names, due again in %s", in)
	}
	d = l.add(web, New{Hostname: "shop.test", Certificate: Private})
	// While the cluster changes, nothing's done, and nothing's wrong
	l.exec(`INSERT INTO setup_runs (cluster_id, kind, status) VALUES ($1, 'upgrade', 'running')`, l.cluster)
	// Its API server is down for some of that
	connects := l.connects
	if in := l.keep(); in < afterFailure-time.Second || in > afterFailure || len(l.have()) != 0 || l.connects != connects {
		t.Errorf("upgrading: due again in %s, with %v, connected %d times", in, l.have(), l.connects-connects)
	}
	if got := l.get(d.ID); got.Status == StatusProblem {
		t.Errorf("upgrading: %s", got.Message)
	}
	l.exec(`UPDATE setup_runs SET status = 'done'`)
	// A change while it's visited has it due at once all the same
	due := l.due()
	if err := Soon(l.ctx, l.pool, l.cluster); err != nil {
		t.Fatal(err)
	}
	if err := l.keeper.keep(l.ctx, &visit{cluster: l.cluster}, due); err != nil {
		t.Fatal(err)
	}
	if time.Until(l.due()) > 0 {
		t.Errorf("due in %s, though it changed meanwhile", time.Until(l.due()))
	}
	// Public traffic being turned off leaves them to that
	l.exec(`UPDATE gateway_nodes SET picked = false`)
	have := l.have()
	if err := l.store.Remove(l.ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	if l.keep(); !slices.Equal(l.have(), have) {
		t.Errorf("touched as public traffic is turned off: %v", l.have())
	}
}

func TestBaseDomain(t *testing.T) {
	l := newLab(t)
	web, api := l.service(l.project, l.env, "web", true), l.service(l.project, l.env, "api", true)
	if _, err := l.store.Add(l.ctx, web, New{}); !errors.Is(err, ErrNoBaseDomain) {
		t.Errorf("generated without a base domain: %v", err)
	}
	set := func(domain string, c Certificate) {
		t.Helper()
		if err := l.store.SetBase(l.ctx, l.cluster, domain, c); err != nil {
			t.Fatal(err)
		}
	}
	set("Apps.example.com", Public)
	d, own := l.add(web, New{Port: 9001}), l.add(api, New{Hostname: "api-shop.other.test", Certificate: Private})
	if d.Hostname != "web-shop.apps.example.com" || !d.Generated || d.Certificate != Public || d.Port != 9001 {
		t.Errorf("generated: %+v", d)
	}
	// More of the same service are other names
	names := map[string]bool{d.Hostname: true}
	for range 3 {
		more := l.add(web, New{})
		if !strings.HasPrefix(more.Hostname, "web-shop-") || names[more.Hostname] {
			t.Errorf("another one: %s, after %v", more.Hostname, names)
		}
		names[more.Hostname] = true
	}
	l.add(api, New{})
	in, err := l.store.InCluster(l.ctx, l.cluster)
	if err != nil || in.Count != 6 || in.Suggested != Public || in.Base == nil {
		t.Fatalf("%+v, %v", in, err)
	}
	if b := in.Base; b.Domain != "apps.example.com" || b.Generated != 5 || len(b.Records) != 1 || b.Records[0].Name != "*.apps.example.com" || b.DNS != nil {
		t.Errorf("base: %+v", b)
	}
	asked := ""
	l.keeper.dns.lookup = func(_ context.Context, name string) ([]netip.Addr, error) {
		if strings.HasPrefix(name, "velrod-") {
			asked = name
		}
		return addrs("203.0.113.7"), nil
	}
	l.keep()
	if in, _ = l.store.InCluster(l.ctx, l.cluster); in.Base.DNS == nil || in.Base.DNS.Leads != Here || !strings.HasSuffix(asked, ".apps.example.com") {
		t.Errorf("its DNS, asked for %s: %+v", asked, in.Base.DNS)
	}

	// Moving it moves the names under it, unless one's taken there
	if err := l.store.SetBase(l.ctx, l.cluster, "other.test", Private); err == nil || !strings.Contains(err.Error(), "api-shop.other.test leads to api in shop already") {
		t.Errorf("moved onto one that's taken: %v", err)
	}
	set("apps.test", Private)
	if d = l.get(d.ID); d.Hostname != "web-shop.apps.test" || d.Certificate != Private || d.DNS != nil {
		t.Errorf("moved: %+v", d)
	}
	if l.keep(); slices.ContainsFunc(l.have(), func(o string) bool { return strings.Contains(o, "example.com") }) {
		t.Errorf("moved: %v", l.have())
	}
	if err := l.store.RemoveBase(l.ctx, l.cluster); err != nil {
		t.Fatal(err)
	}
	if in, _ = l.store.InCluster(l.ctx, l.cluster); in.Base != nil || in.Count != 1 {
		t.Errorf("without a base domain: %+v", in)
	}
	if _, err := l.store.Get(l.ctx, d.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("without a base domain: %v", err)
	}
	if got := l.get(own.ID); got.Hostname != "api-shop.other.test" {
		t.Errorf("one's own went too: %+v", got)
	}

	for _, domain := range []string{"", "https://apps.example.com", "*.apps.example.com", "apps", strings.Repeat(strings.Repeat("a", 60)+".", 4) + "test"} {
		if _, ok := errors.AsType[*validation.Error](l.store.SetBase(l.ctx, l.cluster, domain, Public)); !ok {
			t.Errorf("took %s", domain)
		}
	}
	for _, err := range []error{l.store.SetBase(l.ctx, uuid.New(), "apps.test", Public), l.store.RemoveBase(l.ctx, uuid.New())} {
		if !errors.Is(err, ErrClusterNotFound) {
			t.Errorf("an unknown cluster: %v", err)
		}
	}
	l.exec(`UPDATE gateways SET revision = NULL`)
	if err := l.store.RemoveBase(l.ctx, l.cluster); !errors.Is(err, ErrNoPublicTraffic) {
		t.Errorf("removed without public traffic: %v", err)
	}
	if err := l.store.SetBase(l.ctx, l.cluster, "apps.test", Public); !errors.Is(err, ErrNoPublicTraffic) {
		t.Errorf("without public traffic: %v", err)
	}
	if _, err := l.store.Add(l.ctx, web, New{Hostname: "a.test", Certificate: Public}); !errors.Is(err, ErrNoPublicTraffic) {
		t.Errorf("added without public traffic: %v", err)
	}
	if got := l.get(own.ID); got.Status != StatusOff {
		t.Errorf("one there already: %s", got.Status)
	}
}

// A domain that's renamed while the cluster is brought in step isn't said to be as it was under the name before.
func TestARenameMeanwhileStartsAfresh(t *testing.T) {
	l := newLab(t)
	web := l.service(l.project, l.env, "web", true)
	if err := l.store.SetBase(l.ctx, l.cluster, "apps.test", Private); err != nil {
		t.Fatal(err)
	}
	l.dns["web-shop.apps.test"], l.dns["web-shop.new.test"] = "203.0.113.7", "203.0.113.7"
	d := l.add(web, New{})
	l.keep()
	l.works("web-shop.apps.test", "shop-production")
	if l.keep(); l.get(d.ID).Status != StatusReady {
		t.Fatalf("before: %+v", l.get(d.ID))
	}
	// Someone deleted its redirect, so it's applied again, and renamed as it is
	if err := l.c.Tracker().Delete(httpRoutes.GroupVersionResource, gateway.Namespace, "web-shop.apps.test"); err != nil {
		t.Fatal(err)
	}
	renamed := false
	l.c.PrependReactor("patch", "httproutes", func(k8stesting.Action) (bool, runtime.Object, error) {
		if !renamed {
			renamed = true
			if err := l.store.SetBase(l.ctx, l.cluster, "new.test", Private); err != nil {
				t.Error(err)
			}
		}
		return false, nil, nil
	})
	l.keep()
	// What was read of the name before would show as this one's once its DNS is looked up
	var stale bool
	if err := l.pool.QueryRow(l.ctx, `SELECT state IS NOT NULL FROM domains`).Scan(&stale); err != nil || !renamed || stale {
		t.Errorf("renamed meanwhile, it has the state of the name before: %v, %v", stale, err)
	}
	if time.Until(l.due()) > 0 {
		t.Error("not due at once")
	}
}

// Once public traffic comes in elsewhere, as when its nodes change or one leaves, every name is looked up again.
func TestLooksUpAgainOnceTheClusterMoves(t *testing.T) {
	l := newLab(t)
	if err := l.store.SetBase(l.ctx, l.cluster, "apps.test", Private); err != nil {
		t.Fatal(err)
	}
	d := l.add(l.service(l.project, l.env, "web", true), New{Hostname: "shop.test", Certificate: Private})
	l.dns["shop.test"] = "203.0.113.7"
	// Names are looked up side by side
	var looked atomic.Int32
	lookup := l.keeper.dns.lookup
	l.keeper.dns.lookup = func(ctx context.Context, name string) ([]netip.Addr, error) {
		looked.Add(1)
		return lookup(ctx, name)
	}
	l.keep()
	l.works("shop.test", "shop-production")
	if l.keep(); l.get(d.ID).Status != StatusReady || looked.Load() != 2 {
		t.Fatalf("before, looked up %d times: %+v", looked.Load(), l.get(d.ID))
	}
	l.exec(`UPDATE gateway_nodes SET addresses = '{203.0.113.8}'`)
	l.exec(`UPDATE nodes SET address = '203.0.113.8'`)
	if l.keep(); l.get(d.ID).Status != StatusProblem || looked.Load() != 4 {
		t.Errorf("elsewhere, looked up %d times: %+v", looked.Load(), l.get(d.ID))
	}
}

// Once the cluster lost what was put there for its domains, nothing's said of how they were.
func TestLost(t *testing.T) {
	l := newLab(t)
	d := l.add(l.service(l.project, l.env, "web", true), New{Hostname: "shop.test", Certificate: Private})
	l.dns["shop.test"] = "203.0.113.7"
	l.keep()
	l.works("shop.test", "shop-production")
	l.keep()
	if err := Lost(l.ctx, l.pool, l.cluster); err != nil {
		t.Fatal(err)
	}
	if got := l.get(d.ID); got.Status != StatusPending || got.ExpiresAt != nil || time.Until(l.due()) > 0 {
		t.Errorf("%+v", got)
	}
}

func TestAddRefuses(t *testing.T) {
	l := newLab(t)
	web := l.service(l.project, l.env, "web", true)
	for name, n := range map[string]New{
		"hostname":    {Hostname: "https://shop.test", Certificate: Public},
		"port":        {Hostname: "shop.test", Certificate: Public, Port: 80},
		"certificate": {Hostname: "shop.test", Certificate: "mine"},
	} {
		_, err := l.store.Add(l.ctx, web, n)
		if invalid, ok := errors.AsType[*validation.Error](err); !ok || len(invalid.Fields) != 1 || invalid.Fields[0].Field != name {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := l.store.Add(l.ctx, uuid.New(), New{Hostname: "shop.test", Certificate: Public}); !errors.Is(err, ErrServiceNotFound) {
		t.Errorf("an unknown service: %v", err)
	}
}

// Run finds a cluster that's due by itself, and leaves it once it's in step.
func TestRun(t *testing.T) {
	l := newLab(t)
	d := l.add(l.service(l.project, l.env, "web", true), New{Hostname: "shop.test", Certificate: Private})
	l.dns["shop.test"] = "203.0.113.7"
	ctx, stop := context.WithCancel(l.ctx)
	over := make(chan struct{})
	go func() {
		defer close(over)
		l.keeper.Run(ctx)
	}()
	until := func(what string, done func() bool) {
		t.Helper()
		for end := time.Now().Add(15 * time.Second); !done(); time.Sleep(50 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%s: still %+v", what, l.get(d.ID))
			}
		}
	}
	until("put in", func() bool { return len(l.have()) == 5 })
	l.works("shop.test", "shop-production")
	until("ready", func() bool { return l.get(d.ID).Status == StatusReady })
	until("at rest", func() bool { return time.Until(l.due()) > time.Minute })
	stop()
	<-over
	if l.connects != 1 {
		t.Errorf("connected %d times", l.connects)
	}
}
