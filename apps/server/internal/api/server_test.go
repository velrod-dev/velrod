package api

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/precheck"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
	"github.com/velrod-dev/velrod/apps/server/internal/sshkeys"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

type fakePinger struct{ err error }

func (f fakePinger) Ping(context.Context) error { return f.err }

type fakeNodes struct {
	created   nodes.New
	createErr error
	list      []nodes.Node
}

func (f *fakeNodes) AddWorker(_ context.Context, n nodes.New) (nodes.Node, error) {
	f.created = n
	if f.createErr != nil {
		return nodes.Node{}, f.createErr
	}
	return nodes.Node{ID: uuid.New(), ClusterID: n.ClusterID, ClusterName: "prod", Role: nodes.RoleWorker, Name: n.Name,
		Address: n.Address, SSHPort: n.SSHPort, SSHUser: n.SSHUser, CreatedAt: time.Now()}, nil
}

func (f *fakeNodes) List(context.Context) ([]nodes.Node, error) { return f.list, nil }

func (f *fakeNodes) Get(_ context.Context, id uuid.UUID) (nodes.Node, error) {
	for _, n := range f.list {
		if n.ID == id {
			return n, nil
		}
	}
	return nodes.Node{}, nodes.ErrNotFound
}

type fakeClusters struct {
	created   clusters.New
	createErr error
	list      []clusters.Cluster
}

func (f *fakeClusters) Create(_ context.Context, n clusters.New) (clusters.Cluster, error) {
	f.created = n
	if f.createErr != nil {
		return clusters.Cluster{}, f.createErr
	}
	return clusters.Cluster{ID: uuid.New(), Name: n.Name, KubernetesVersion: n.KubernetesVersion, CreatedAt: time.Now()}, nil
}

func (f *fakeClusters) Get(_ context.Context, id uuid.UUID) (clusters.Cluster, error) {
	for _, c := range f.list {
		if c.ID == id {
			return c, nil
		}
	}
	return clusters.Cluster{}, clusters.ErrNotFound
}

func (f *fakeClusters) List(context.Context) ([]clusters.Cluster, error) { return f.list, nil }

// handler builds the API over fakes; stores left out become empty ones
func handler(s Stores) http.Handler {
	return NewHandler(testStores(s), nil, testHosts)
}

// testStores fills in the stores s leaves out with fakes, among them sessions where testToken signs in testUser.
func testStores(s Stores) Stores {
	if s.DB == nil {
		s.DB = fakePinger{}
	}
	if s.Clusters == nil {
		s.Clusters = &fakeClusters{}
	}
	if s.Nodes == nil {
		s.Nodes = &fakeNodes{}
	}
	if s.SSHKeys == nil {
		s.SSHKeys = fakeKeys{}
	}
	if s.Prechecks == nil {
		s.Prechecks = &fakePrechecks{}
	}
	if s.Sessions == nil {
		s.Sessions = newFakeSessions()
	}
	if s.Users == nil {
		s.Users = &fakeUsers{}
	}
	if s.Metrics == nil {
		s.Metrics = &fakeMetrics{}
	}
	return s
}

// testHosts holds the host httptest's requests are for
var testHosts = []string{"example.com"}

type fakeKeys struct {
	key sshkeys.Key
	err error
}

func (f fakeKeys) Get(context.Context) (sshkeys.Key, error) { return f.key, f.err }

// do sends a request signed in as testUser.
func do(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	return send(h, signedIn(req), body)
}

// doSignedOut sends a request without a session cookie.
func doSignedOut(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	return send(h, httptest.NewRequest(method, path, strings.NewReader(body)), body)
}

func send(h http.Handler, req *http.Request, body string) *httptest.ResponseRecorder {
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// signedIn adds the cookie of testUser's session to req.
func signedIn(req *http.Request) *http.Request {
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: testToken})
	return req
}

// getSignedIn gets url signed in as testUser.
func getSignedIn(url string) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	return http.DefaultClient.Do(signedIn(req))
}

func decodeProblem(t *testing.T, rec *httptest.ResponseRecorder) Problem {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("Content-Type = %q, want application/problem+json", ct)
	}
	var p Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("decode problem: %v (body %q)", err, rec.Body.String())
	}
	return p
}

func TestHealthz(t *testing.T) {
	// Liveness must not depend on the database
	rec := do(t, handler(Stores{DB: fakePinger{err: errors.New("down")}}), http.MethodGet, "/healthz", "")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if body := rec.Body.String(); body != "ok" {
		t.Fatalf("body = %q, want %q", body, "ok")
	}
}

func TestHealthzRejectsOtherMethods(t *testing.T) {
	rec := do(t, handler(Stores{}), http.MethodPost, "/healthz", "")

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
	}
}

func TestReadyz(t *testing.T) {
	tests := []struct {
		name       string
		pingErr    error
		wantStatus int
		wantBody   string
	}{
		{name: "database reachable", wantStatus: http.StatusOK, wantBody: "ok"},
		{name: "database down", pingErr: errors.New("connection refused"), wantStatus: http.StatusServiceUnavailable, wantBody: "database unavailable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := do(t, handler(Stores{DB: fakePinger{err: tt.pingErr}}), http.MethodGet, "/readyz", "")
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			if body := rec.Body.String(); body != tt.wantBody {
				t.Fatalf("body = %q, want %q", body, tt.wantBody)
			}
		})
	}
}

// failingServer fails one operation the way a bug or an outage would.
type failingServer struct{ server }

func (*failingServer) GetLiveness(context.Context, GetLivenessRequestObject) (GetLivenessResponseObject, error) {
	return nil, errors.New("password authentication failed for user velrod")
}

func TestHandlerErrorsDoNotReachClients(t *testing.T) {
	rec := do(t, newHandler(&failingServer{}, newFakeSessions(), nil, testHosts), http.MethodGet, "/healthz", "")

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
	if body := rec.Body.String(); strings.Contains(body, "password") {
		t.Fatalf("response leaks the internal error: %q", body)
	}
	if p := decodeProblem(t, rec); p.Status != http.StatusInternalServerError {
		t.Fatalf("problem status = %d, want %d", p.Status, http.StatusInternalServerError)
	}
}

func TestListNodes(t *testing.T) {
	// A server in UTC+3 must still answer in UTC
	created := time.Date(2026, 12, 2, 10, 0, 0, 0, time.FixedZone("UTC+3", 3*60*60))
	cluster := uuid.New()
	store := &fakeNodes{list: []nodes.Node{
		{ID: uuid.New(), ClusterID: cluster, ClusterName: "prod", Role: nodes.RoleControlPlane, Status: nodes.StatusSetUp, Name: "cp-1",
			Address: "10.0.0.1", SSHPort: 22, SSHUser: "root", InternalIP: netip.MustParseAddr("192.168.1.10"), CreatedAt: created},
		{ID: uuid.New(), ClusterID: cluster, ClusterName: "prod", Role: nodes.RoleWorker, Status: nodes.StatusRollingBack, Removing: true,
			Name: "worker-1", Address: "10.0.0.2", SSHPort: 2222, SSHUser: "admin", CreatedAt: created},
	}}
	rec := do(t, handler(Stores{Nodes: store}), http.MethodGet, "/api/v1/nodes", "")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	var got struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Items) != 2 || got.Items[0]["name"] != "cp-1" || got.Items[1]["sshPort"] != float64(2222) {
		t.Fatalf("items = %v", got.Items)
	}
	for _, key := range []string{"id", "clusterId", "clusterName", "role", "status", "removing", "name", "address", "sshPort", "sshUser", "internalIp", "createdAt"} {
		if _, ok := got.Items[0][key]; !ok {
			t.Errorf("node is missing %q: %v", key, got.Items[0])
		}
	}
	if got.Items[0]["role"] != "control-plane" || got.Items[0]["internalIp"] != "192.168.1.10" {
		t.Errorf("node = %v, want role control-plane and internalIp 192.168.1.10", got.Items[0])
	}
	if got.Items[0]["status"] != "set-up" || got.Items[1]["status"] != "rolling-back" {
		t.Errorf("statuses = %v and %v, want set-up and rolling-back", got.Items[0]["status"], got.Items[1]["status"])
	}
	if got.Items[0]["removing"] != false || got.Items[1]["removing"] != true {
		t.Errorf("removing = %v and %v, want false and true", got.Items[0]["removing"], got.Items[1]["removing"])
	}
	// An unset internal IP is left out rather than sent as an empty string
	if _, ok := got.Items[1]["internalIp"]; ok {
		t.Errorf("worker has internalIp %v, want it absent", got.Items[1]["internalIp"])
	}
	if got.Items[0]["createdAt"] != "2026-12-02T07:00:00Z" {
		t.Errorf("createdAt = %v, want 2026-12-02T07:00:00Z", got.Items[0]["createdAt"])
	}
}

func TestGetNode(t *testing.T) {
	n := nodes.Node{ID: uuid.New(), ClusterID: uuid.New(), ClusterName: "prod", Role: nodes.RoleWorker, Status: nodes.StatusChecked, Name: "worker-2",
		Address: "10.0.0.3", SSHPort: 22, SSHUser: "root", CreatedAt: time.Now()}
	h := handler(Stores{Nodes: &fakeNodes{list: []nodes.Node{n}}})
	rec := do(t, h, http.MethodGet, "/api/v1/nodes/"+n.ID.String(), "")
	var got Node
	if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != http.StatusOK || err != nil || got.ID != n.ID || got.ClusterName != "prod" || got.Status != NodeStatusChecked {
		t.Errorf("status %d, node %+v, %v", rec.Code, got, err)
	}
	rec = do(t, h, http.MethodGet, "/api/v1/nodes/"+uuid.NewString(), "")
	if p := decodeProblem(t, rec); rec.Code != http.StatusNotFound || p.Title != "Node not found" {
		t.Errorf("unknown node: %d %+v", rec.Code, p)
	}
}

func TestListNodesEmptyIsAnArray(t *testing.T) {
	rec := do(t, handler(Stores{}), http.MethodGet, "/api/v1/nodes", "")

	if body := strings.TrimSpace(rec.Body.String()); body != `{"items":[]}` {
		t.Fatalf("body = %s, want {\"items\":[]}", body)
	}
}

func TestCreateNodeDefaultsThePort(t *testing.T) {
	store := &fakeNodes{}
	prechecks := &fakePrechecks{}
	cluster := uuid.New()
	rec := do(t, handler(Stores{Nodes: store, Prechecks: prechecks}), http.MethodPost, "/api/v1/nodes",
		`{"clusterId":"`+cluster.String()+`","name":"worker-1","address":"10.0.0.1","sshUser":"root"}`)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d (body %s)", rec.Code, http.StatusCreated, rec.Body.String())
	}
	if store.created.SSHPort != 22 || store.created.ClusterID != cluster {
		t.Fatalf("stored %+v, want the default port 22 in cluster %s", store.created, cluster)
	}
	var m Node
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m.Name != "worker-1" || m.SSHPort != 22 || m.Role != Worker {
		t.Fatalf("node = %+v", m)
	}
	// A worker joining a cluster that's set up starts with its own checks
	if len(prechecks.startedNodes) != 1 || prechecks.startedNodes[0] != m.ID {
		t.Errorf("checks started for %v, want the new node %s", prechecks.startedNodes, m.ID)
	}
}

func TestCreateNodeAddsItWhateverItsChecksSay(t *testing.T) {
	// Before setup, the cluster's checks cover the node; any other trouble starting its own leaves it to be started again
	for _, startErr := range []error{precheck.ErrNotSetUp, errors.New("connection reset")} {
		prechecks := &fakePrechecks{startNodeErr: startErr}
		rec := do(t, handler(Stores{Nodes: &fakeNodes{}, Prechecks: prechecks}), http.MethodPost, "/api/v1/nodes",
			`{"clusterId":"`+uuid.NewString()+`","name":"worker-1","address":"10.0.0.1","sshUser":"root"}`)
		if rec.Code != http.StatusCreated || len(prechecks.startedNodes) != 1 {
			t.Errorf("starting its checks failing with %v: status %d, %d starts; want 201 after one", startErr, rec.Code, len(prechecks.startedNodes))
		}
	}
}

func TestCreateNodeErrors(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		storeErr   error
		wantStatus int
		wantTitle  string
		wantFields []string
	}{
		{
			name:       "invalid fields",
			body:       `{"clusterId":"` + uuid.NewString() + `","name":"CP","address":"x","sshUser":"root"}`,
			storeErr:   &validation.Error{Fields: []validation.FieldError{{Field: "name", Message: "bad"}, {Field: "sshPort", Message: "bad"}}},
			wantStatus: http.StatusBadRequest,
			wantTitle:  "Invalid node",
			wantFields: []string{"name", "sshPort"},
		},
		{
			name:       "unknown cluster",
			body:       `{"clusterId":"` + uuid.NewString() + `","name":"worker-1","address":"10.0.0.1","sshUser":"root"}`,
			storeErr:   nodes.ErrClusterNotFound,
			wantStatus: http.StatusBadRequest,
			wantTitle:  "Invalid node",
			wantFields: []string{"clusterId"},
		},
		{
			name:       "name taken",
			body:       `{"clusterId":"` + uuid.NewString() + `","name":"worker-1","address":"10.0.0.1","sshUser":"root"}`,
			storeErr:   nodes.ErrNameTaken,
			wantStatus: http.StatusConflict,
			wantTitle:  "Node already exists",
			wantFields: []string{"name"},
		},
		{
			name:       "address taken",
			body:       `{"clusterId":"` + uuid.NewString() + `","name":"worker-2","address":"10.0.0.1","sshUser":"root"}`,
			storeErr:   nodes.ErrAddressTaken,
			wantStatus: http.StatusConflict,
			wantTitle:  "Node already exists",
			wantFields: []string{"address"},
		},
		{
			name:       "setup unfinished",
			body:       `{"clusterId":"` + uuid.NewString() + `","name":"worker-2","address":"10.0.0.2","sshUser":"root"}`,
			storeErr:   nodes.ErrSetupUnfinished,
			wantStatus: http.StatusConflict,
			wantTitle:  "Setup unfinished",
			wantFields: []string{"clusterId"},
		},
		{
			name:       "cluster rolling back",
			body:       `{"clusterId":"` + uuid.NewString() + `","name":"worker-2","address":"10.0.0.2","sshUser":"root"}`,
			storeErr:   scope.ErrRollingBack,
			wantStatus: http.StatusConflict,
			wantTitle:  "Rolling back",
			wantFields: []string{"clusterId"},
		},
		{
			// Answered as every operation answers it, whichever asked
			name:       "cluster upgrading",
			body:       `{"clusterId":"` + uuid.NewString() + `","name":"worker-2","address":"10.0.0.2","sshUser":"root"}`,
			storeErr:   scope.ErrUpgrading,
			wantStatus: http.StatusConflict,
			wantTitle:  "Upgrading",
		},
		{
			name:       "malformed JSON",
			body:       `{"name":`,
			wantStatus: http.StatusBadRequest,
			wantTitle:  "Malformed request",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := do(t, handler(Stores{Nodes: &fakeNodes{createErr: tt.storeErr}}), http.MethodPost, "/api/v1/nodes", tt.body)

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, tt.wantStatus, rec.Body.String())
			}
			p := decodeProblem(t, rec)
			if p.Title != tt.wantTitle || p.Status != tt.wantStatus {
				t.Fatalf("problem = %+v, want title %q status %d", p, tt.wantTitle, tt.wantStatus)
			}
			var fields []string
			if p.Errors != nil {
				for _, f := range *p.Errors {
					fields = append(fields, f.Field)
				}
			}
			if strings.Join(fields, ",") != strings.Join(tt.wantFields, ",") {
				t.Fatalf("field errors = %v, want %v", fields, tt.wantFields)
			}
		})
	}
}

// fieldNames returns the fields a problem lists, in order.
func fieldNames(p Problem) []string {
	var fields []string
	if p.Errors != nil {
		for _, f := range *p.Errors {
			fields = append(fields, f.Field)
		}
	}
	return fields
}

func TestCreateClusterAppliesTheContractDefaults(t *testing.T) {
	store := &fakeClusters{}
	rec := do(t, handler(Stores{Clusters: store}), http.MethodPost, "/api/v1/clusters", `{
		"name": "prod", "cni": "cilium",
		"nodes": [
			{"role": "control-plane", "name": "cp-1", "address": "10.0.0.1", "sshUser": "root"},
			{"role": "worker", "name": "worker-1", "address": "10.0.0.2", "sshPort": 2222, "sshUser": "admin", "internalIp": "192.168.1.11"}
		]}`)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d (body %s)", rec.Code, http.StatusCreated, rec.Body.String())
	}
	got := store.created
	if got.KubernetesVersion != "1.37" || got.ContainerRuntime != clusters.RuntimeContainerd || got.CNI != clusters.CNICilium ||
		got.PodNetworkCIDR != "10.244.0.0/16" || got.ServiceCIDR != "10.96.0.0/12" || got.DNSDomain != "cluster.local" ||
		got.ControlPlaneEndpoint != "" || got.ScheduleOnControlPlane || got.KubectlForSSHUser {
		t.Fatalf("stored %+v, want the contract's defaults", got)
	}
	if len(got.Nodes) != 2 || got.Nodes[0].Role != nodes.RoleControlPlane || got.Nodes[0].SSHPort != 22 ||
		got.Nodes[1].SSHPort != 2222 || got.Nodes[1].InternalIP != "192.168.1.11" {
		t.Fatalf("nodes = %+v", got.Nodes)
	}
}

func TestCreateClusterErrors(t *testing.T) {
	body := `{"name":"prod","cni":"flannel","nodes":[
		{"role":"control-plane","name":"cp-1","address":"10.0.0.1","sshUser":"root"},
		{"role":"worker","name":"worker-1","address":"10.0.0.2","sshUser":"root"}]}`
	tests := []struct {
		name       string
		body       string
		storeErr   error
		wantStatus int
		wantFields []string
	}{
		{
			name: "invalid fields",
			body: body,
			storeErr: &validation.Error{Fields: []validation.FieldError{
				{Field: "podNetworkCidr", Message: "bad"}, {Field: "nodes[1].address", Message: "bad"}}},
			wantStatus: http.StatusBadRequest,
			wantFields: []string{"podNetworkCidr", "nodes[1].address"},
		},
		{"name taken", body, clusters.ErrNameTaken, http.StatusConflict, []string{"name"}},
		{"node address taken", body, &clusters.NodeError{Index: 1, Err: nodes.ErrAddressTaken}, http.StatusConflict, []string{"nodes[1].address"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := do(t, handler(Stores{Clusters: &fakeClusters{createErr: tt.storeErr}}), http.MethodPost, "/api/v1/clusters", tt.body)

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if got := fieldNames(decodeProblem(t, rec)); strings.Join(got, ",") != strings.Join(tt.wantFields, ",") {
				t.Fatalf("field errors = %v, want %v", got, tt.wantFields)
			}
		})
	}
}

func TestListClusters(t *testing.T) {
	created := time.Date(2026, 12, 3, 10, 0, 0, 0, time.FixedZone("UTC+3", 3*60*60))
	id := uuid.New()
	store := &fakeClusters{list: []clusters.Cluster{{
		ID: id, Name: "prod", KubernetesVersion: "1.37", ContainerRuntime: clusters.RuntimeContainerd, CNI: clusters.CNIFlannel,
		PodNetworkCIDR: netip.MustParsePrefix("10.244.0.0/16"), ServiceCIDR: netip.MustParsePrefix("10.96.0.0/12"),
		DNSDomain: "cluster.local", CreatedAt: created,
		Nodes: []nodes.Node{{ID: uuid.New(), ClusterID: id, ClusterName: "prod", Role: nodes.RoleControlPlane, Name: "cp-1",
			Address: "10.0.0.1", SSHPort: 22, SSHUser: "root", CreatedAt: created}},
	}}}
	rec := do(t, handler(Stores{Clusters: store}), http.MethodGet, "/api/v1/clusters", "")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	var got struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	c := got.Items[0]
	if c["podNetworkCidr"] != "10.244.0.0/16" || c["createdAt"] != "2026-12-03T07:00:00Z" || c["cni"] != "flannel" || c["deleting"] != false ||
		c["kubectlForSshUser"] != false {
		t.Fatalf("cluster = %v", c)
	}
	// An unset endpoint is left out rather than sent as an empty string
	if _, ok := c["controlPlaneEndpoint"]; ok {
		t.Errorf("controlPlaneEndpoint = %v, want it absent", c["controlPlaneEndpoint"])
	}
	if nodes, ok := c["nodes"].([]any); !ok || len(nodes) != 1 {
		t.Fatalf("nodes = %v, want one", c["nodes"])
	}
}

func TestGetSSHKey(t *testing.T) {
	// A server in UTC+3 must still answer in UTC
	created := time.Date(2026, 12, 3, 10, 0, 0, 0, time.FixedZone("UTC+3", 3*60*60))
	keys := fakeKeys{key: sshkeys.Key{
		ID:          uuid.New(),
		PublicKey:   "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIKBrp2yHUKy6Vn9eaWq4u9ttP2tv571MkuohmD/B7NFE velrod",
		Fingerprint: "SHA256:Dv8zkQzYvPvEAqAlRo21cTAB9gDw/EiZzMY3Rx53qx4",
		CreatedAt:   created,
	}}
	rec := do(t, handler(Stores{SSHKeys: keys}), http.MethodGet, "/api/v1/ssh-key", "")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (body %s)", rec.Code, http.StatusOK, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"publicKey":   keys.key.PublicKey,
		"fingerprint": keys.key.Fingerprint,
		"createdAt":   "2026-12-03T07:00:00Z",
	}
	if len(got) != len(want) {
		t.Fatalf("body = %v, want exactly %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
}

func TestGetSSHKeyFailureIsAGenericError(t *testing.T) {
	rec := do(t, handler(Stores{SSHKeys: fakeKeys{err: sshkeys.ErrNoKey}}), http.MethodGet, "/api/v1/ssh-key", "")

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
	if p := decodeProblem(t, rec); p.Title != "Internal server error" {
		t.Fatalf("problem = %+v, want the generic internal error", p)
	}
}

// testTLS returns TLS settings to serve at 127.0.0.1 with, and a client that trusts them and speaks HTTP/2 as browsers
// do, from httptest's own certificate.
func testTLS(t *testing.T) (*tls.Config, *http.Client) {
	t.Helper()
	ts := httptest.NewUnstartedServer(nil)
	ts.EnableHTTP2 = true
	ts.StartTLS()
	t.Cleanup(ts.Close)
	return &tls.Config{Certificates: ts.TLS.Certificates}, ts.Client()
}

func TestServeShutsDownWhenContextIsCancelled(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	tlsConfig, client := testTLS(t)
	go func() { done <- serve(ctx, ln, handler(Stores{}), tlsConfig) }()

	resp, err := client.Get("https://" + ln.Addr().String() + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve returned %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not return after the context was cancelled")
	}
}

func TestRoutingBesideTheDashboard(t *testing.T) {
	s := Stores{DB: fakePinger{}, Clusters: &fakeClusters{}, Nodes: &fakeNodes{}, SSHKeys: fakeKeys{}, Prechecks: &fakePrechecks{}}
	dashboard := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "dashboard") })
	h := NewHandler(testStores(s), dashboard, testHosts)

	for _, path := range []string{"/", "/clusters/01a24c86-9f71-703b-a8d7-02651f045d8f", "/assets/index-Kmvvoj1b.js"} {
		if rec := do(t, h, http.MethodGet, path, ""); rec.Body.String() != "dashboard" {
			t.Errorf("%s: status %d, body %q", path, rec.Code, rec.Body.String())
		}
	}
	for _, path := range []string{"/api/v1/clusters", "/healthz"} {
		if rec := do(t, h, http.MethodGet, path, ""); rec.Code != http.StatusOK || rec.Body.String() == "dashboard" {
			t.Errorf("%s: status %d, body %q", path, rec.Code, rec.Body.String())
		}
	}
	// An API path no operation has is a problem, never the dashboard's page
	rec := do(t, h, http.MethodGet, "/api/v1/nope", "")
	if p := decodeProblem(t, rec); rec.Code != http.StatusNotFound || p.Title != "Not found" {
		t.Errorf("status %d, problem %+v", rec.Code, p)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" {
		t.Errorf("headers %v", rec.Header())
	}
}

func TestCrossSiteRequestsAreRefused(t *testing.T) {
	h := handler(Stores{})
	for _, c := range []struct {
		name, method, site, mode, dest, origin string
		refused                                bool
	}{
		{"from the dashboard", http.MethodPost, "same-origin", "cors", "empty", "http://example.com", false},
		{"typed in or bookmarked", http.MethodGet, "none", "navigate", "document", "", false},
		{"from a client that isn't a browser", http.MethodPost, "", "", "", "", false},
		{"a link to an API URL on another site", http.MethodGet, "cross-site", "navigate", "document", "", false},
		{"a form another site posts", http.MethodPost, "cross-site", "navigate", "document", "https://evil.example", true},
		{"a fetch from another site", http.MethodPost, "cross-site", "no-cors", "empty", "https://evil.example", true},
		{"a read from another site", http.MethodGet, "cross-site", "cors", "empty", "https://evil.example", true},
		{"a fetch from a sibling subdomain", http.MethodPost, "same-site", "cors", "empty", "https://other.example.com", true},
		{"an embed on another site", http.MethodGet, "cross-site", "navigate", "embed", "", true},
		// Browsers too old to send Sec-Fetch headers
		{"from the dashboard, in an older browser", http.MethodPost, "", "", "", "http://example.com", false},
		{"a form another site posts, in an older browser", http.MethodPost, "", "", "", "https://evil.example", true},
		{"a form a sandboxed page posts, in an older browser", http.MethodPost, "", "", "", "null", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(c.method, "/api/v1/clusters", strings.NewReader(""))
			for k, v := range map[string]string{"Sec-Fetch-Site": c.site, "Sec-Fetch-Mode": c.mode, "Sec-Fetch-Dest": c.dest, "Origin": c.origin} {
				if v != "" {
					req.Header.Set(k, v)
				}
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if refused := rec.Code == http.StatusForbidden; refused != c.refused {
				t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
			}
			if c.refused {
				if p := decodeProblem(t, rec); p.Title != "Cross-site request refused" {
					t.Errorf("problem %+v", p)
				}
			}
			if rec.Header().Get("Vary") != "Sec-Fetch-Site, Sec-Fetch-Mode, Sec-Fetch-Dest" {
				t.Errorf("Vary = %q", rec.Header().Get("Vary"))
			}
		})
	}
}

func TestRequestsForOtherHostsAreRefused(t *testing.T) {
	h := NewHandler(testStores(Stores{Clusters: &fakeClusters{}}), nil, []string{"velrod.tailnet.example"})
	for _, c := range []struct {
		host    string
		refused bool
	}{
		{"localhost:8080", false},
		{"velrod.localhost:8080", false},
		{"127.0.0.1:8080", false},
		{"[::1]:8080", false},
		{"100.64.0.7:8080", false},
		{"velrod.tailnet.example", false},
		{"Velrod.Tailnet.Example.:8080", false},
		// A page at attacker.example:8080 whose DNS rebinds to Velrod's address is same-origin to the browser
		{"attacker.example:8080", true},
		{"velrod.tailnet.example.attacker.example", true},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/clusters", nil)
		req.Host = c.host
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if refused := rec.Code == http.StatusForbidden; refused != c.refused {
			t.Errorf("%s: status %d, body %s", c.host, rec.Code, rec.Body.String())
			continue
		}
		if c.refused {
			if p := decodeProblem(t, rec); p.Title != "Unknown host" || p.Detail == nil || !strings.Contains(*p.Detail, " at "+hostName(c.host)+", add that to "+HostsEnv) {
				t.Errorf("%s: problem %+v", c.host, p)
			}
		}
	}
}
