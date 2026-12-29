package metrics

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

// fakeLogin is a login to a node whose connections reach this machine, where the test serves the node's kubelet and,
// on the control plane, the API server.
type fakeLogin struct {
	lab   *lab
	dead  atomic.Bool
	close atomic.Int32
	mu    sync.Mutex
	// conns are the connections made through the login, which end with it, as SSH channels do
	conns []net.Conn
	// hostReads counts the times host.sh ran, which prints the lab worker's first read, then its second
	hostReads int
}

// kill ends the login as a dropped SSH connection does, with every connection through it.
func (f *fakeLogin) kill() {
	f.dead.Store(true)
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.conns {
		c.Close()
	}
}

func (f *fakeLogin) Run(_ context.Context, cmd string, stdin io.Reader) (remote.Output, error) {
	if f.dead.Load() {
		return remote.Output{}, errors.New("the connection is gone")
	}
	switch {
	case cmd == "id -u":
		return remote.Output{Stdout: []byte("0\n")}, nil
	case cmd == "true":
		return remote.Output{}, nil
	case cmd == "bash -c "+remote.Quote(hostScript):
		if f.lab.hostDown.Load() {
			return remote.Output{ExitCode: 1, Stderr: []byte("bash: line 1: /proc/uptime: Permission denied\n")}, nil
		}
		f.mu.Lock()
		f.hostReads++
		read := "a"
		if f.hostReads > 1 {
			read = "b"
		}
		f.mu.Unlock()
		out, err := os.ReadFile("testdata/host-worker-1-" + read + ".txt")
		return remote.Output{Stdout: out}, err
	case strings.Contains(cmd, "=== configPath"):
		// A kubelet as kubeadm runs it, whose config names no certificate
		return remote.Output{Stdout: []byte("=== args\n/usr/bin/kubelet\n--config=/var/lib/kubelet/config.yaml\n=== configPath\n" +
			"/var/lib/kubelet/config.yaml\n=== config\napiVersion: kubelet.config.k8s.io/v1beta1\nkind: KubeletConfiguration\n")}, nil
	case strings.Contains(cmd, "BEGIN CERTIFICATE"):
		return remote.Output{Stdout: f.lab.kubeletCertPEM()}, nil
	case strings.Contains(cmd, "create token"):
		// The account as this Velrod gives it, at its revision
		if !strings.Contains(cmd, "ensure_account "+kube.Observer.Revision+" <<'\\''VELROD'\\''\n") {
			return remote.Output{ExitCode: 1, Stderr: []byte("unexpected manifest")}, nil
		}
		return remote.Output{Stdout: []byte(f.lab.accessOutput())}, nil
	}
	return remote.Output{ExitCode: 127, Stderr: []byte("unexpected command " + cmd)}, nil
}

func (*fakeLogin) Stream(context.Context, string, io.Reader, io.Writer) (remote.Output, error) {
	return remote.Output{}, errors.ErrUnsupported
}

func (f *fakeLogin) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if f.dead.Load() {
		return nil, errors.New("the connection is gone")
	}
	var d net.Dialer
	c, err := d.DialContext(ctx, network, addr)
	if err == nil {
		f.mu.Lock()
		f.conns = append(f.conns, c)
		f.mu.Unlock()
	}
	return c, err
}

func (f *fakeLogin) Close() error {
	f.close.Add(1)
	return nil
}

// lab is a cluster of a control plane and a worker, as the API server and kubelets serve it on this machine.
type lab struct {
	t        *testing.T
	api      *httptest.Server
	kubelets map[string]*httptest.Server
	// summaries are what each node's kubelet answers, by node name; a node without one answers 500
	summaries sync.Map
	// nodes are the Nodes the API server lists
	nodeNames []string
	// tokens counts the tokens access.sh printed, and issued is the latest; apiStatus, when set, is what the API server
	// answers
	tokens    atomic.Int32
	issued    atomic.Value
	apiStatus atomic.Int32
	// hostDown makes host.sh fail on every node
	hostDown atomic.Bool
	// objects are the lists the API server answers besides Nodes, by path, a page of pageSize at a time when it's set;
	// lists counts the pages it answered
	objects  map[string][]json.RawMessage
	pageSize int
	lists    atomic.Int32
	// dials counts each node's logins, and refused makes them fail
	mu      sync.Mutex
	logins  map[string]*fakeLogin
	dials   map[string]int
	refused map[string]bool
	// kubeletCert is the certificate the kubelets serve, which signs itself, as kubeadm leaves it; filesCert, when
	// set, is what the nodes' files hold in its place
	kubeletCert tls.Certificate
	filesCert   []byte
}

// newCert makes a certificate for 127.0.0.1, signed by parent, or by itself when parent is nil.
func newCert(t *testing.T, parent *tls.Certificate, isCA bool) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, IsCA: isCA}
	signer, signerKey := tmpl, any(key)
	if parent != nil {
		signer, signerKey = parent.Leaf, parent.PrivateKey
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, signer, &key.PublicKey, signerKey)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
}

func newLab(t *testing.T) *lab {
	l := &lab{t: t, kubelets: map[string]*httptest.Server{}, nodeNames: []string{"cp-1", "worker-1"},
		logins: map[string]*fakeLogin{}, dials: map[string]int{}, refused: map[string]bool{}, kubeletCert: newCert(t, nil, false)}
	l.api = httptest.NewTLSServer(http.HandlerFunc(l.serveAPI))
	t.Cleanup(l.api.Close)
	for _, name := range l.nodeNames {
		k := httptest.NewUnstartedServer(l.serveKubelet(name))
		k.TLS = &tls.Config{Certificates: []tls.Certificate{l.kubeletCert}}
		k.StartTLS()
		t.Cleanup(k.Close)
		l.kubelets[name] = k
	}
	l.summaries.Store("cp-1", readSummary(t, "summary-cp-1.json"))
	l.summaries.Store("worker-1", readSummary(t, "summary-worker-1.json"))
	raw, err := os.ReadFile("testdata/cluster-lab.json")
	if err != nil {
		t.Fatal(err)
	}
	var lists map[string]struct{ Items []json.RawMessage }
	if err := json.Unmarshal(raw, &lists); err != nil {
		t.Fatal(err)
	}
	l.objects = map[string][]json.RawMessage{"/api/v1/pods": lists["pods"].Items, "/api/v1/events": lists["events"].Items,
		"/apis/apps/v1/deployments": lists["deployments"].Items, "/apis/apps/v1/statefulsets": lists["statefulsets"].Items,
		"/apis/apps/v1/daemonsets": lists["daemonsets"].Items, "/apis/apps/v1/replicasets": lists["replicasets"].Items}
	return l
}

// token is a service account token that expires in an hour, numbered n.
func token(n int32) string {
	payload, _ := json.Marshal(map[string]any{"exp": time.Now().Add(time.Hour).Unix(), "n": n})
	return "e30." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
}

func (l *lab) accessOutput() string {
	tok := token(l.tokens.Add(1))
	l.issued.Store(tok)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: l.api.Certificate().Raw})
	return fmt.Sprintf("=== token\n%s\n=== server\n%s\n=== ca\n%s", tok, l.api.URL, ca)
}

func (l *lab) kubeletCertPEM() []byte {
	cert := l.filesCert
	if cert == nil {
		cert = l.kubeletCert.Leaf.Raw
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert})
}

func (l *lab) authorized(r *http.Request) bool {
	tok, _ := l.issued.Load().(string)
	return tok != "" && r.Header.Get("Authorization") == "Bearer "+tok
}

func (l *lab) serveAPI(w http.ResponseWriter, r *http.Request) {
	if status := l.apiStatus.Load(); status != 0 {
		w.WriteHeader(int(status))
		_ = json.NewEncoder(w).Encode(map[string]string{"kind": "Status", "message": "Unauthorized"})
		return
	}
	if !l.authorized(r) {
		http.Error(w, "no", http.StatusForbidden)
		return
	}
	if r.URL.Path == "/readyz" && r.URL.RawQuery == "verbose" {
		body, _ := os.ReadFile("testdata/readyz-lab.txt")
		_, _ = w.Write(body)
		return
	}
	if items, ok := l.objects[r.URL.Path]; ok {
		l.servePage(w, r, items)
		return
	}
	if r.URL.Path != "/api/v1/nodes" {
		http.Error(w, "no", http.StatusForbidden)
		return
	}
	var items []map[string]any
	for _, name := range l.nodeNames {
		_, p, _ := net.SplitHostPort(l.kubelets[name].Listener.Addr().String())
		port, _ := strconv.Atoi(p)
		items = append(items, map[string]any{
			"metadata": map[string]any{"name": name},
			"status": map[string]any{
				"capacity":        map[string]string{"cpu": "2", "memory": "3977436Ki", "pods": "110", "ephemeral-storage": "20430812Ki"},
				"allocatable":     map[string]string{"cpu": "2", "memory": "3875036Ki", "pods": "110", "ephemeral-storage": "18829902676"},
				"conditions":      []map[string]any{{"type": "Ready", "status": "True", "reason": "KubeletReady", "lastTransitionTime": "2026-12-14T19:06:27Z"}},
				"addresses":       []map[string]string{{"type": "InternalIP", "address": "127.0.0.1"}, {"type": "Hostname", "address": name}},
				"daemonEndpoints": map[string]any{"kubeletEndpoint": map[string]int{"Port": port}},
				"nodeInfo":        map[string]string{"kubeletVersion": "v1.37.4", "containerRuntimeVersion": "containerd://2.4.3", "architecture": "amd64"},
			},
		})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
}

// servePage answers a list a page at a time, as the API server does: pageSize objects to a page when set, or as many
// as the limit asks for, with a continue token naming where the next page starts.
func (l *lab) servePage(w http.ResponseWriter, r *http.Request, items []json.RawMessage) {
	q := r.URL.Query()
	if r.URL.Path == "/api/v1/events" && q.Get("fieldSelector") != "type=Warning" {
		http.Error(w, "Velrod lists warnings only", http.StatusBadRequest)
		return
	}
	size, _ := strconv.Atoi(q.Get("limit"))
	if l.pageSize > 0 {
		size = l.pageSize
	}
	start, _ := strconv.Atoi(q.Get("continue"))
	end := min(start+size, len(items))
	next := ""
	if end < len(items) {
		next = strconv.Itoa(end)
	}
	l.lists.Add(1)
	_ = json.NewEncoder(w).Encode(map[string]any{"metadata": map[string]string{"continue": next}, "items": items[start:end]})
}

func (l *lab) serveKubelet(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/stats/summary" || !l.authorized(r) {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		s, ok := l.summaries.Load(name)
		if !ok {
			http.Error(w, "Internal Error: failed to get node info", http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(s)
	}
}

func (l *lab) dial(_ context.Context, t remote.Target, _ ssh.Signer, _ ssh.PublicKey) (remote.Login, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	name := map[string]string{"10.0.0.1": "cp-1", "10.0.0.2": "worker-1"}[t.Address]
	l.dials[name]++
	if l.refused[name] {
		return nil, fmt.Errorf("%w: connection refused", remote.ErrUnreachable)
	}
	f := &fakeLogin{lab: l}
	l.logins[name] = f
	return f, nil
}

func (l *lab) dialsOf(name string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.dials[name]
}

type fakeKeys struct{ signer ssh.Signer }

func (f fakeKeys) Signer(context.Context) (ssh.Signer, error) { return f.signer, nil }

// collector reads the lab's cluster, which it returns.
func (l *lab) collector() (*Collector, clusters.Cluster) {
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(key)
	cl := clusters.Cluster{ID: uuid.New(), Name: "lab", SetUp: true, Nodes: []nodes.Node{
		{ID: uuid.New(), Role: nodes.RoleControlPlane, Status: nodes.StatusSetUp, Name: "cp-1", Address: "10.0.0.1", SSHPort: 22, SSHUser: "root"},
		{ID: uuid.New(), Role: nodes.RoleWorker, Status: nodes.StatusSetUp, Name: "worker-1", Address: "10.0.0.2", SSHPort: 22, SSHUser: "root"},
	}}
	c := &Collector{keys: fakeKeys{signer}, dial: l.dial, now: time.Now, states: map[uuid.UUID]*clusterState{},
		hostKeys: func(context.Context, uuid.UUID) (map[uuid.UUID]ssh.PublicKey, error) {
			return map[uuid.UUID]ssh.PublicKey{cl.Nodes[0].ID: signer.PublicKey(), cl.Nodes[1].ID: signer.PublicKey()}, nil
		}}
	return c, cl
}

// readOnce reads the cluster as the collector's next read would.
func readOnce(c *Collector, cl clusters.Cluster, mark time.Time) ([]Sample, map[string]healthUpdate) {
	st := c.states[cl.ID]
	if st == nil {
		st = &clusterState{c: c, links: map[uuid.UUID]*nodeLink{}}
		c.states[cl.ID] = st
	}
	r := st.read(context.Background(), cl, mark)
	byName := map[string]healthUpdate{}
	for _, h := range r.health {
		for _, n := range cl.Nodes {
			if n.ID == h.nodeID {
				byName[n.Name] = h
			}
		}
	}
	return r.samples, byName
}

func TestReadsEveryNodeThroughItsLogin(t *testing.T) {
	l := newLab(t)
	c, cl := l.collector()
	mark := time.Now().Truncate(Interval)

	samples, health := readOnce(c, cl, mark)
	if len(samples) != 2 || len(health) != 2 {
		t.Fatalf("%d samples, health %+v", len(samples), health)
	}
	for _, name := range []string{"cp-1", "worker-1"} {
		h := health[name]
		if !h.read || h.problem != "" || h.kubernetes == nil || h.kubernetes.KubeletVersion != "v1.37.4" ||
			h.kubernetes.Allocatable.Memory != 3875036*1024 || h.kubernetes.Capacity.CPUCores != 2 || len(h.kubernetes.Conditions) != 1 {
			t.Errorf("%s: %+v", name, h)
		}
	}
	for _, s := range samples {
		if !s.At.Equal(mark) || s.MemoryWorkingSet == nil || s.CPUCores != nil || !near(s.Load, 0) || s.DiskWrites != nil {
			t.Errorf("first sample %+v", s)
		}
	}
	// What each node said of itself, as the login's own user, never through sudo
	for _, name := range []string{"cp-1", "worker-1"} {
		if h := health[name].host; h == nil || !h.booted.Equal(time.Unix(1797279532, 0)) || len(h.filesystems) != 2 {
			t.Errorf("%s: host %+v", name, h)
		}
	}

	// The next read keeps the logins and the token, and has rates
	for _, name := range []string{"cp-1", "worker-1"} {
		s, _ := l.summaries.Load(name)
		l.summaries.Store(name, later(s.(summary), Interval, 3e9, 15_000, 1_500, 0, 0))
	}
	samples, health = readOnce(c, cl, mark.Add(Interval))
	if len(samples) != 2 || l.dialsOf("cp-1") != 1 || l.dialsOf("worker-1") != 1 || l.tokens.Load() != 1 {
		t.Fatalf("%d samples, %d and %d logins, %d tokens", len(samples), l.dialsOf("cp-1"), l.dialsOf("worker-1"), l.tokens.Load())
	}
	for _, s := range samples {
		if !near(s.CPUCores, 0.2) || !near(s.NetworkReceive, 1000) || !near(s.Load, 0.16) || !near(s.DiskWrites, 80/15.29) {
			t.Errorf("rates %v %v, load %v, disk writes %v", s.CPUCores, s.NetworkReceive, s.Load, s.DiskWrites)
		}
	}

	// When the node can't say, the kubelet's sample stays, and the health says why the rest is missing
	l.hostDown.Store(true)
	samples, health = readOnce(c, cl, mark.Add(2*Interval))
	if h := health["worker-1"]; len(samples) != 2 || !h.read || h.host != nil ||
		h.problem != "Velrod read the kubelet on worker-1, but not its load, disks and filesystems: bash: line 1: /proc/uptime: Permission denied." {
		t.Errorf("%d samples, worker-1 %+v", len(samples), h)
	}
	if samples[0].MemoryWorkingSet == nil || samples[0].Load != nil {
		t.Errorf("sample without the node's own read: %+v", samples[0])
	}
}

func TestReadsTheClusterOnceAMinute(t *testing.T) {
	l := newLab(t)
	// Pods a few to a page, which Velrod follows to the end
	l.pageSize = 3
	l.summaries.Store("cp-1", readSummary(t, "summary-pods-cp-1.json"))
	l.summaries.Store("worker-1", readSummary(t, "summary-pods-worker-1.json"))
	c, cl := l.collector()
	st := &clusterState{c: c, links: map[uuid.UUID]*nodeLink{}}
	c.states[cl.ID] = st
	mark := time.Date(2026, 12, 15, 13, 13, 45, 0, time.UTC)

	// At once, then on each minute
	r := st.read(t.Context(), cl, mark)
	if r.state == nil || r.state.problem != "" || r.state.snapshot == nil || r.state.clusterID != cl.ID {
		t.Fatalf("first read: state %+v", r.state)
	}
	s := r.state.snapshot
	if s.Nodes != 2 || s.NodesReady != 2 || len(s.Pods) != 10 || len(s.Workloads) != 3 || !s.ControlPlane.Ready || len(s.ControlPlane.Components) != 4 {
		t.Errorf("snapshot: %d of %d nodes ready, %d pods, %d workloads, control plane %+v", s.NodesReady, s.Nodes, len(s.Pods), len(s.Workloads), s.ControlPlane)
	}
	// What each Pod uses, from both kubelets, kept as history too, by the node it's on
	if flannel := s.Workloads[0]; !near(flannel.CPUCores, (6080191+4675591)/1e9) {
		t.Errorf("flannel %+v", flannel)
	}
	onWorker := 0
	for _, p := range r.state.pods {
		if p.nodeID == cl.Nodes[1].ID {
			onWorker++
		}
		if !p.at.Equal(mark) || p.memory == nil {
			t.Errorf("pod sample %+v", p)
		}
	}
	if len(r.state.pods) != 10 || onWorker != 2 || cl.Nodes[1].Name != "worker-1" {
		t.Errorf("%d pod samples, %d on worker-1", len(r.state.pods), onWorker)
	}
	if l.lists.Load() < 6+3 {
		t.Errorf("%d pages listed; want the 10 Pods over 4 of them", l.lists.Load())
	}
	// 13:14:00 is on the minute; the reads after it aren't, until 13:15:00
	for i, want := range []bool{true, false, false, false, true} {
		m := mark.Add(time.Duration(i+1) * Interval)
		if r := st.read(t.Context(), cl, m); (r.state != nil) != want || (want && r.state.snapshot == nil) {
			t.Errorf("read at %v: state %+v; want one %v", m.Format(time.TimeOnly), r.state, want)
		}
	}

	// When the account can't list what's needed, the state says why
	delete(l.objects, "/apis/apps/v1/statefulsets")
	r = st.read(t.Context(), cl, mark.Add(135*time.Second))
	if r.state == nil || r.state.snapshot != nil || !strings.HasPrefix(r.state.problem, "Velrod couldn't read the cluster's Pods and workloads from its API server: it answered 403 Forbidden") ||
		len(r.samples) != 2 {
		t.Errorf("state %+v, %d samples", r.state, len(r.samples))
	}
}

func TestSaysWhyANodeCouldntBeRead(t *testing.T) {
	l := newLab(t)
	c, cl := l.collector()
	mark := time.Now().Truncate(Interval)

	// The worker's kubelet fails, which leaves the login, still working, open
	l.summaries.Delete("worker-1")
	samples, health := readOnce(c, cl, mark)
	worker := health["worker-1"]
	if len(samples) != 1 || worker.read || worker.kubernetes == nil ||
		!strings.Contains(worker.problem, "Velrod couldn't read the kubelet on worker-1 at 127.0.0.1:") || !strings.Contains(worker.problem, "500 Internal Server Error") {
		t.Errorf("%d samples, worker %+v", len(samples), worker)
	}
	if l.logins["worker-1"].close.Load() != 0 {
		t.Error("closed a login that still works")
	}

	// A node the API server doesn't list
	l.nodeNames = []string{"cp-1"}
	_, health = readOnce(c, cl, mark.Add(Interval))
	if h := health["worker-1"]; h.problem != "The cluster has no Node named worker-1." || h.kubernetes != nil {
		t.Errorf("worker without a Node: %+v", h)
	}
}

func TestBacksOffNodesItCantLogInTo(t *testing.T) {
	l := newLab(t)
	c, cl := l.collector()
	mark := time.Now().Truncate(Interval)
	l.refused["worker-1"] = true

	_, health := readOnce(c, cl, mark)
	want := health["worker-1"].problem
	if !strings.HasPrefix(want, "Velrod couldn't log in to worker-1: ") || l.dialsOf("worker-1") != 1 {
		t.Fatalf("problem %q after %d logins", want, l.dialsOf("worker-1"))
	}
	// It waits Interval after the first failure, then twice as long after the next
	_, health = readOnce(c, cl, mark.Add(Interval/2))
	if health["worker-1"].problem != want || l.dialsOf("worker-1") != 1 {
		t.Errorf("tried again too soon: %d logins, %q", l.dialsOf("worker-1"), health["worker-1"].problem)
	}
	readOnce(c, cl, mark.Add(Interval))
	readOnce(c, cl, mark.Add(2*Interval))
	if l.dialsOf("worker-1") != 2 {
		t.Errorf("%d logins after backing off twice", l.dialsOf("worker-1"))
	}
	l.refused["worker-1"] = false
	_, health = readOnce(c, cl, mark.Add(3*Interval))
	if !health["worker-1"].read || l.dialsOf("worker-1") != 3 {
		t.Errorf("after the node came back: %+v, %d logins", health["worker-1"], l.dialsOf("worker-1"))
	}
}

func TestGetsAnotherTokenOnceRefused(t *testing.T) {
	l := newLab(t)
	c, cl := l.collector()
	mark := time.Now().Truncate(Interval)
	readOnce(c, cl, mark)

	l.apiStatus.Store(http.StatusUnauthorized)
	_, health := readOnce(c, cl, mark.Add(Interval))
	if h := health["cp-1"]; !strings.HasPrefix(h.problem, "Velrod couldn't read the cluster's Nodes from its API server: it answered 401 Unauthorized") ||
		h.problem != health["worker-1"].problem {
		t.Errorf("health %+v", health)
	}
	l.apiStatus.Store(0)
	samples, _ := readOnce(c, cl, mark.Add(2*Interval))
	if len(samples) != 2 || l.tokens.Load() != 2 {
		t.Errorf("%d samples with %d tokens", len(samples), l.tokens.Load())
	}
}

func TestLogsInAgainOnceALoginDies(t *testing.T) {
	l := newLab(t)
	c, cl := l.collector()
	mark := time.Now().Truncate(Interval)
	readOnce(c, cl, mark)

	// The control plane's login dies: the API server, reached through it, is gone until Velrod logs in again
	l.logins["cp-1"].kill()
	var health map[string]healthUpdate
	_, health = readOnce(c, cl, mark.Add(Interval))
	if !strings.HasPrefix(health["cp-1"].problem, "Velrod couldn't read the cluster's Nodes") || l.logins["cp-1"].close.Load() != 1 {
		t.Fatalf("health %+v, %d closes", health["cp-1"], l.logins["cp-1"].close.Load())
	}
	samples, health := readOnce(c, cl, mark.Add(2*Interval))
	if len(samples) != 2 || l.dialsOf("cp-1") != 2 || l.tokens.Load() != 1 {
		t.Errorf("%d samples, %d logins, %d tokens: %+v", len(samples), l.dialsOf("cp-1"), l.tokens.Load(), health)
	}
}

func TestTrustsOnlyTheKubeletsOwnCertificate(t *testing.T) {
	l := newLab(t)
	c, cl := l.collector()
	// The nodes' files hold some other certificate, and the cluster's CA didn't sign the one served
	l.filesCert = newCert(t, nil, false).Leaf.Raw
	mark := time.Now().Truncate(Interval)
	_, health := readOnce(c, cl, mark)
	if p := health["worker-1"].problem; !strings.Contains(p, "certificate that isn't in the files its flags, its config or kubeadm name") {
		t.Errorf("problem %q", p)
	}
	// Once the files hold it, as after the kubelet renewed it, Velrod reads them again and trusts it
	l.filesCert = nil
	readOnce(c, cl, mark.Add(Interval))
	samples, _ := readOnce(c, cl, mark.Add(2*Interval))
	if len(samples) != 2 {
		t.Errorf("%d samples after the certificate was read again", len(samples))
	}
}

func TestTrustsKubeletCertificatesTheClusterCASigns(t *testing.T) {
	ca := newCert(t, nil, true)
	signed := newCert(t, &ca, false)
	l := &link{kubeletCerts: [][]byte{newCert(t, nil, false).Leaf.Raw}}
	state := tls.ConnectionState{PeerCertificates: []*x509.Certificate{signed.Leaf}}
	if err := l.verifyKubelet(state); !errors.Is(err, errKubeletCert) {
		t.Errorf("before Velrod read the CA: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca.Leaf)
	l.clusterCA.Store(pool)
	if err := l.verifyKubelet(state); err != nil {
		t.Errorf("signed by the cluster's CA: %v", err)
	}
	if err := l.verifyKubelet(tls.ConnectionState{PeerCertificates: []*x509.Certificate{newCert(t, nil, false).Leaf}}); !errors.Is(err, errKubeletCert) {
		t.Errorf("signed by neither: %v", err)
	}
}

func TestReadsOnlyNodesInSetUpClusters(t *testing.T) {
	cl := clusters.Cluster{SetUp: true}
	n := nodes.Node{Status: nodes.StatusSetUp}
	for _, status := range []nodes.Status{nodes.StatusSetUp, nodes.StatusUpgrading, nodes.StatusUpgradeFailed} {
		if !Collects(cl, nodes.Node{Status: status}) {
			t.Errorf("a set-up cluster's %s node isn't read", status)
		}
	}
	// Nor is a worker still joining, which has no Node to read yet
	for _, c := range []struct {
		cl clusters.Cluster
		n  nodes.Node
	}{{clusters.Cluster{}, n}, {clusters.Cluster{SetUp: true, Deleting: true}, n}, {cl, nodes.Node{Status: nodes.StatusSetUp, Removing: true}},
		{cl, nodes.Node{Status: nodes.StatusChecking}}, {cl, nodes.Node{Status: nodes.StatusChecksFailed}}, {cl, nodes.Node{Status: nodes.StatusSettingUp}},
		{cl, nodes.Node{Status: nodes.StatusSetupFailed}}, {cl, nodes.Node{Status: nodes.StatusRollingBack}}} {
		if Collects(c.cl, c.n) {
			t.Errorf("reads %+v of %+v", c.n, c.cl)
		}
	}
}

// A node that stays out of reach waits maxBackoff between logins however long it lasts, rather than the wait overflowing.
func TestBackoffStaysCappedThroughALongOutage(t *testing.T) {
	l := newLab(t)
	c, cl := l.collector()
	l.refused["worker-1"] = true
	st := &clusterState{c: c, links: map[uuid.UUID]*nodeLink{}}
	nl := &nodeLink{}
	now := time.Now()
	// Past 64 failures the shift of the old wait gave 0, and before it some went negative
	for range 70 {
		now = nl.retryAt
		if now.IsZero() {
			now = time.Now()
		}
		if err := st.open(t.Context(), nl, cl.Nodes[1], ed25519PublicKey(t), now); err == nil {
			t.Fatal("logged in to a refused node")
		}
	}
	if wait := nl.retryAt.Sub(now); nl.failures != 70 || wait != maxBackoff {
		t.Errorf("after %d failures, waits %v", nl.failures, wait)
	}
}

func ed25519PublicKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return key
}
