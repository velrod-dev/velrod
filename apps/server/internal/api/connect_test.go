package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/connect"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

type fakeConnector struct {
	found  connect.Found
	err    error
	logins []remote.Target
}

func (f *fakeConnector) Discover(_ context.Context, login remote.Target) (connect.Found, error) {
	f.logins = append(f.logins, login)
	return f.found, f.err
}

func TestDiscoverCluster(t *testing.T) {
	c := &fakeConnector{found: connect.Found{
		Name: "Lab", Release: "v1.37.3", KubernetesVersion: "1.37", ContainerRuntime: clusters.RuntimeContainerd, CNI: clusters.CNIFlannel,
		PodNetworkCIDR: "10.244.0.0/16", ServiceCIDR: "10.96.0.0/12", DNSDomain: "cluster.local",
		Nodes: []connect.FoundNode{
			{Name: "cp-1", Role: nodes.RoleControlPlane, InternalIP: "192.168.122.254", MachineID: "65d7", Ready: true},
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
