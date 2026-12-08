package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/connect"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

type fakeConnector struct {
	found  connect.Found
	err    error
	logins []remote.Target
	// given is the cluster Connect was given, and connected what it returns
	given, connected clusters.New
}

func (f *fakeConnector) Discover(_ context.Context, login remote.Target) (connect.Found, error) {
	f.logins = append(f.logins, login)
	return f.found, f.err
}

func (f *fakeConnector) Connect(_ context.Context, n clusters.New) (clusters.New, error) {
	f.given = n
	return f.connected, f.err
}

func TestDiscoverCluster(t *testing.T) {
	c := &fakeConnector{found: connect.Found{
		Name: "Lab", Release: "v1.37.3", KubernetesVersion: "1.37", ContainerRuntime: clusters.RuntimeContainerd, CNI: clusters.CNIFlannel,
		PodNetworkCIDR: "10.244.0.0/16", ServiceCIDR: "10.96.0.0/12", DNSDomain: "cluster.local",
		Nodes: []connect.FoundNode{
			{Name: "cp-1", Role: nodes.RoleControlPlane, InternalIP: "192.168.122.254", Identity: nodes.Identity{MachineID: "65d7"}, Ready: true},
			{Name: "worker-1", Role: nodes.RoleWorker},
		},
	}}
	rec := do(t, handler(Stores{Connector: c}), http.MethodPost, "/api/v1/clusters/discover", `{"address":" CP-1.Example.com ","sshUser":"root"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (body %s)", rec.Code, rec.Body.String())
	}
	// Logged in at the canonical address, on the contract's default port
	if want := (remote.Target{Address: "cp-1.example.com", Port: 22, User: "root"}); len(c.logins) != 1 || c.logins[0] != want {
		t.Errorf("logged in as %+v, want %+v", c.logins, want)
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	// Problems is an empty list rather than null, and what the cluster lacks is left out
	if problems, ok := got["problems"].([]any); !ok || len(problems) != 0 {
		t.Errorf("problems = %#v, want an empty list", got["problems"])
	}
	if _, ok := got["controlPlaneEndpoint"]; ok {
		t.Errorf("controlPlaneEndpoint = %v, want it left out", got["controlPlaneEndpoint"])
	}
	var d DiscoveredCluster
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	if d.Name != "Lab" || d.KubernetesVersion != "1.37" || *d.ContainerRuntime != Containerd || *d.Cni != Flannel || *d.PodNetworkCidr != "10.244.0.0/16" {
		t.Errorf("cluster = %+v", d)
	}
	if len(d.Nodes) != 2 || *d.Nodes[0].InternalIP != "192.168.122.254" || !d.Nodes[0].Ready || d.Nodes[1].InternalIP != nil || d.Nodes[1].Role != Worker {
		t.Errorf("nodes = %+v", d.Nodes)
	}
}

func TestDiscoverClusterErrors(t *testing.T) {
	t.Run("an invalid login", func(t *testing.T) {
		c := &fakeConnector{}
		rec := do(t, handler(Stores{Connector: c}), http.MethodPost, "/api/v1/clusters/discover", `{"address":"ssh://10.0.0.1","sshPort":0,"sshUser":"Root"}`)
		p := decodeProblem(t, rec)
		var fields []string
		if p.Errors != nil {
			for _, e := range *p.Errors {
				fields = append(fields, e.Field)
			}
		}
		if rec.Code != http.StatusBadRequest || !slices.Equal(fields, []string{"address", "sshPort", "sshUser"}) || len(c.logins) != 0 {
			t.Errorf("status %d, fields %q, logins %d; want 400 naming each field, before logging in", rec.Code, fields, len(c.logins))
		}
	})

	t.Run("a cluster Velrod couldn't read", func(t *testing.T) {
		reason := "The server refused Velrod's key for root. Run the authorize command on the server as root, then check again."
		rec := do(t, handler(Stores{Connector: &fakeConnector{err: &connect.UnreadError{Reason: reason}}}), http.MethodPost,
			"/api/v1/clusters/discover", `{"address":"10.0.0.1","sshUser":"root"}`)
		p := decodeProblem(t, rec)
		if rec.Code != http.StatusUnprocessableEntity || p.Detail == nil || *p.Detail != reason {
			t.Errorf("status %d, problem %+v; want 422 saying why", rec.Code, p)
		}
	})

	t.Run("Velrod's own failure", func(t *testing.T) {
		rec := do(t, handler(Stores{Connector: &fakeConnector{err: errors.New("read Velrod's SSH key: decrypt: wrong key")}}), http.MethodPost,
			"/api/v1/clusters/discover", `{"address":"10.0.0.1","sshUser":"root"}`)
		if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "decrypt") {
			t.Errorf("status %d, body %s; want a 500 that keeps the cause to the server", rec.Code, rec.Body.String())
		}
	})
}

func TestConnectCluster(t *testing.T) {
	connected := clusters.New{Name: "Lab", KubernetesVersion: "1.37", Nodes: []nodes.New{
		{Role: nodes.RoleControlPlane, Name: "cp-1", Address: "192.168.122.254", SSHPort: 22, SSHUser: "root", InternalIP: "192.168.122.254", Connected: true},
	}}
	c := &fakeConnector{connected: connected}
	store := &fakeClusters{}
	rec := do(t, handler(Stores{Connector: c, Clusters: store}), http.MethodPost, "/api/v1/clusters/connect", `{"name":"Lab","nodes":[
		{"role":"control-plane","name":"cp-1","address":"192.168.122.254","sshUser":"root"},
		{"role":"worker","name":"worker-1","address":"192.168.122.47","sshPort":2222,"sshUser":"ops"}]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d (body %s)", rec.Code, rec.Body.String())
	}
	// Each login as given, on the contract's default port when left out
	want := clusters.New{Name: "Lab", Nodes: []nodes.New{
		{Role: nodes.RoleControlPlane, Name: "cp-1", Address: "192.168.122.254", SSHPort: 22, SSHUser: "root"},
		{Role: nodes.RoleWorker, Name: "worker-1", Address: "192.168.122.47", SSHPort: 2222, SSHUser: "ops"},
	}}
	if !reflect.DeepEqual(c.given, want) {
		t.Errorf("connected %+v, want %+v", c.given, want)
	}
	// Stored as the connector found it
	if !reflect.DeepEqual(store.created, connected) {
		t.Errorf("stored %+v, want %+v", store.created, connected)
	}
	var got Cluster
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Name != "Lab" {
		t.Errorf("cluster = %+v, %v", got, err)
	}
}

func TestConnectClusterErrors(t *testing.T) {
	body := `{"name":"Lab","nodes":[{"role":"control-plane","name":"cp-1","address":"10.0.0.1","sshUser":"root"},
		{"role":"worker","name":"worker-1","address":"10.0.0.2","sshUser":"root"}]}`
	fields := func(p Problem) map[string]string {
		out := map[string]string{}
		if p.Errors != nil {
			for _, e := range *p.Errors {
				out[e.Field] = e.Message
			}
		}
		return out
	}
	for _, tt := range []struct {
		name                string
		connectErr, saveErr error
		status              int
		title               string
		fields              map[string]string
	}{
		{"an invalid login", &validation.Error{Fields: []validation.FieldError{{Field: "nodes[1].sshPort", Message: "must be between 1 and 65535"}}}, nil,
			http.StatusBadRequest, "Invalid cluster", map[string]string{"nodes[1].sshPort": "must be between 1 and 65535"}},
		{"a cluster Velrod couldn't read", &connect.UnreadError{Reason: "10.0.0.1 on port 22 refused the connection."}, nil,
			http.StatusUnprocessableEntity, "Couldn't read the cluster", map[string]string{}},
		{"a worker's login that failed", &connect.NotConnectedError{Reason: "Velrod needs to log in to each node as root, at the server that runs its Node.",
			Nodes: []connect.NodeProblem{{Index: 1, Name: "worker-1", Reason: "10.0.0.2 is the server that runs cp-1, not worker-1."}}}, nil,
			http.StatusUnprocessableEntity, "Couldn't connect the cluster", map[string]string{"nodes[1]": "10.0.0.2 is the server that runs cp-1, not worker-1."}},
		{"a cluster Velrod doesn't manage", &connect.NotConnectedError{Reason: "The cluster runs Kubernetes 1.34.6, and Velrod manages 1.37, 1.36 and 1.35."}, nil,
			http.StatusUnprocessableEntity, "Couldn't connect the cluster", map[string]string{}},
		{"a name another cluster has", nil, clusters.ErrNameTaken,
			http.StatusConflict, "Cluster clashes with existing data", map[string]string{"name": "is already used by another cluster"}},
		{"a node Velrod has already", nil, &clusters.NodeError{Index: 1, Err: nodes.ErrAddressTaken},
			http.StatusConflict, "Cluster clashes with existing data", map[string]string{"nodes[1].address": "is already used by another node on the same SSH port"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			store := &fakeClusters{createErr: tt.saveErr}
			rec := do(t, handler(Stores{Connector: &fakeConnector{err: tt.connectErr}, Clusters: store}), http.MethodPost, "/api/v1/clusters/connect", body)
			p := decodeProblem(t, rec)
			if rec.Code != tt.status || p.Title != tt.title || !reflect.DeepEqual(fields(p), tt.fields) {
				t.Errorf("status %d, problem %+v, fields %v; want %d %q with %v", rec.Code, p, fields(p), tt.status, tt.title, tt.fields)
			}
			if tt.connectErr != nil && store.created.Name != "" {
				t.Errorf("stored %+v, want nothing stored", store.created)
			}
		})
	}

	t.Run("the detail says why", func(t *testing.T) {
		err := &connect.NotConnectedError{Reason: "Velrod needs to log in to each node as root, at the server that runs its Node.",
			Nodes: []connect.NodeProblem{{Index: 1, Name: "worker-1", Reason: "10.0.0.2 on port 22 refused the connection."}}}
		p := decodeProblem(t, do(t, handler(Stores{Connector: &fakeConnector{err: err}}), http.MethodPost, "/api/v1/clusters/connect", body))
		want := "Velrod needs to log in to each node as root, at the server that runs its Node. worker-1: 10.0.0.2 on port 22 refused the connection."
		if p.Detail == nil || *p.Detail != want {
			t.Errorf("detail = %v, want %q", p.Detail, want)
		}
	})

	t.Run("Velrod's own failure", func(t *testing.T) {
		rec := do(t, handler(Stores{Connector: &fakeConnector{err: errors.New("read Velrod's SSH key: decrypt: wrong key")}}), http.MethodPost,
			"/api/v1/clusters/connect", body)
		if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "decrypt") {
			t.Errorf("status %d, body %s; want a 500 that keeps the cause to the server", rec.Code, rec.Body.String())
		}
	})
}

func TestClustersSayWhetherVelrodConnectedThem(t *testing.T) {
	node := func(connected bool) nodes.Node {
		return nodes.Node{ID: uuid.New(), Role: nodes.RoleControlPlane, Name: "cp-1", Status: nodes.StatusSetUp, Connected: connected}
	}
	for _, connected := range []bool{true, false} {
		c := clusters.Cluster{ID: uuid.New(), Name: "Lab", SetUp: true, Connected: connected, Nodes: []nodes.Node{node(connected)}}
		rec := do(t, handler(Stores{Clusters: &fakeClusters{list: []clusters.Cluster{c}}}), http.MethodGet, "/api/v1/clusters/"+c.ID.String(), "")
		var got struct {
			Connected *bool `json:"connected"`
			Nodes     []struct {
				Connected *bool `json:"connected"`
			} `json:"nodes"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		// Always there, false included, as the contract requires
		if got.Connected == nil || *got.Connected != connected || len(got.Nodes) != 1 || got.Nodes[0].Connected == nil || *got.Nodes[0].Connected != connected {
			t.Errorf("connected %v: body %s", connected, rec.Body.String())
		}
	}
}
