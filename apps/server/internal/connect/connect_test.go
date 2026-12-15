package connect

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

// labLogins names the Lab cluster with a login for each of its Nodes, the worker first.
func labLogins() clusters.New {
	return clusters.New{Name: "Lab", Nodes: []nodes.New{
		{Role: nodes.RoleWorker, Name: "worker-1", Address: "192.168.122.47", SSHPort: 22, SSHUser: "ops"},
		{Role: nodes.RoleControlPlane, Name: "cp-1", Address: "192.168.122.254", SSHPort: 22, SSHUser: "root"},
	}}
}

// labServers are the Lab's servers: the control plane, logged in to as root, and the worker, through sudo.
func labServers(t *testing.T) (cp, worker *reaching, all map[string]*reaching) {
	cp = at(t, &fakeServer{access: "root", id: labCP, read: labOutput(t)})
	worker = at(t, &fakeServer{access: "sudo", id: labWorker})
	return cp, worker, map[string]*reaching{"192.168.122.254:22": cp, "192.168.122.47:22": worker}
}

func TestConnect(t *testing.T) {
	cp, worker, servers := labServers(t)
	got, err := dialing(t, servers).Connect(t.Context(), labLogins())
	if err != nil {
		t.Fatal(err)
	}
	// The cluster's settings as it has them, and each node as given, with its InternalIP and its server's host key
	want := clusters.New{Name: "Lab", KubernetesVersion: "1.37", ContainerRuntime: clusters.RuntimeContainerd, CNI: clusters.CNIFlannel,
		PodNetworkCIDR: "10.244.0.0/16", ServiceCIDR: "10.96.0.0/12", DNSDomain: "cluster.local", Nodes: []nodes.New{
			{Role: nodes.RoleWorker, Name: "worker-1", Address: "192.168.122.47", SSHPort: 22, SSHUser: "ops", InternalIP: "192.168.122.47",
				Connected: true, HostKey: worker.key},
			{Role: nodes.RoleControlPlane, Name: "cp-1", Address: "192.168.122.254", SSHPort: 22, SSHUser: "root", InternalIP: "192.168.122.254",
				Connected: true, HostKey: cp.key},
		}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	// Only read on each server, then give Velrod's account its access, through the control plane
	if want := []string{"the access check", "sudo -n bash -s with the identity command"}; !slices.Equal(worker.ran, want) || !worker.closed {
		t.Errorf("on the worker, ran %q, closed %v; want %q, then the login closed", worker.ran, worker.closed, want)
	}
	if want := []string{"the access check", "bash -s with the identity command", "bash -s with read.sh", "bash -s with the account"}; !slices.Equal(cp.ran, want) || !cp.closed {
		t.Errorf("on the control plane, ran %q, closed %v; want %q, then the login closed", cp.ran, cp.closed, want)
	}
}

func TestConnectRefuses(t *testing.T) {
	notConnected := func(t *testing.T, err error) *NotConnectedError {
		t.Helper()
		e, ok := errors.AsType[*NotConnectedError](err)
		if !ok {
			t.Fatalf("err = %v, want a *NotConnectedError", err)
		}
		return e
	}

	t.Run("invalid logins, before logging in", func(t *testing.T) {
		_, _, servers := labServers(t)
		n := labLogins()
		n.Nodes[0].Role, n.Nodes[0].SSHPort = nodes.RoleControlPlane, 0
		_, err := dialing(t, servers).Connect(t.Context(), n)
		invalid, ok := errors.AsType[*validation.Error](err)
		if !ok || len(invalid.Fields) != 2 || invalid.Fields[0].Field != "nodes" || invalid.Fields[1].Field != "nodes[0].sshPort" {
			t.Fatalf("err = %v, want the cluster's two control planes and the worker's port", err)
		}
		for _, s := range servers {
			if len(s.ran) != 0 {
				t.Errorf("ran %q, want nothing", s.ran)
			}
		}
	})

	t.Run("a control plane Velrod can't read", func(t *testing.T) {
		_, worker, servers := labServers(t)
		servers["192.168.122.254:22"] = &reaching{err: fmt.Errorf("%w: ssh: unable to authenticate", remote.ErrAuth)}
		_, err := dialing(t, servers).Connect(t.Context(), labLogins())
		if _, ok := errors.AsType[*UnreadError](err); !ok || len(worker.ran) != 0 {
			t.Errorf("err = %v, ran %q on the worker; want an *UnreadError, before logging in to the worker", err, worker.ran)
		}
	})

	t.Run("a cluster Velrod doesn't manage", func(t *testing.T) {
		cp, worker, servers := labServers(t)
		cp.read.Stdout = []byte(strings.Replace(lab(t), `"gitVersion": "v1.37.3"`, `"gitVersion": "v1.34.6"`, 1))
		_, err := dialing(t, servers).Connect(t.Context(), labLogins())
		e := notConnected(t, err)
		if e.Reason != "The cluster runs Kubernetes 1.34.6, and Velrod manages 1.37, 1.36 and 1.35." || len(e.Nodes) != 0 || len(worker.ran) != 0 {
			t.Errorf("err = %+v, ran %q on the worker; want why, before logging in to the worker", e, worker.ran)
		}
	})

	t.Run("a Node with no login", func(t *testing.T) {
		_, worker, servers := labServers(t)
		n := labLogins()
		n.Nodes[0].Name = "worker-2"
		_, err := dialing(t, servers).Connect(t.Context(), n)
		e := notConnected(t, err)
		want := &NotConnectedError{
			Reason: "There's no login here for the cluster's Node worker-1. Read the cluster again, and give a login for each of its Nodes.",
			Nodes:  []NodeProblem{{0, "worker-2", "The cluster has no Node named worker-2."}},
		}
		if !reflect.DeepEqual(e, want) || len(worker.ran) != 0 {
			t.Errorf("err = %+v, ran %q on the worker; want %+v, before logging in to the worker", e, worker.ran, want)
		}
	})

	t.Run("a cluster that refuses Velrod's account", func(t *testing.T) {
		cp, worker, servers := labServers(t)
		cp.grant = remote.Output{ExitCode: 1, Stderr: []byte(`Error from server (Forbidden): clusterroles.rbac.authorization.k8s.io "velrod:observer" is forbidden` + "\n")}
		_, err := dialing(t, servers).Connect(t.Context(), labLogins())
		e := notConnected(t, err)
		want := "Velrod couldn't give its read-only account, velrod-observer, which reads the nodes' usage, access to the cluster: " +
			`Error from server (Forbidden): clusterroles.rbac.authorization.k8s.io "velrod:observer" is forbidden.`
		if e.Reason != want || len(e.Nodes) != 0 || len(worker.ran) != 2 || !cp.closed {
			t.Errorf("err = %+v, ran %q on the worker, closed the control plane's login %v; want %q, after logging in to the worker", e, worker.ran, cp.closed, want)
		}
	})

	t.Run("Nodes named the other way round", func(t *testing.T) {
		_, _, servers := labServers(t)
		n := labLogins()
		n.Nodes[0].Name, n.Nodes[1].Name = "cp-1", "worker-1"
		_, err := dialing(t, servers).Connect(t.Context(), n)
		want := &NotConnectedError{
			Reason: "The cluster's Nodes aren't the ones named here. Read the cluster again, and give a login for each of its Nodes.",
			Nodes: []NodeProblem{{0, "cp-1", "cp-1 is the cluster's control plane, not a worker."},
				{1, "worker-1", "worker-1 is a worker, not the cluster's control plane."}},
		}
		if e := notConnected(t, err); !reflect.DeepEqual(e, want) {
			t.Errorf("err = %+v, want %+v", e, want)
		}
	})

	for _, tc := range []struct {
		name string
		// server is what's at worker-1's login
		server func(t *testing.T) *reaching
		want   string
	}{
		{"a worker that refuses Velrod's key", func(*testing.T) *reaching {
			return &reaching{err: fmt.Errorf("%w: ssh: unable to authenticate", remote.ErrAuth)}
		}, "The server refused Velrod's key for ops. Run the authorize command on the server as ops, then check again."},
		{"a worker without root", func(t *testing.T) *reaching { return at(t, &fakeServer{access: "password", id: labWorker}) },
			"ops can't use sudo without a password."},
		{"a login to the control plane's server", func(t *testing.T) *reaching { return at(t, &fakeServer{access: "sudo", id: labCP}) },
			"192.168.122.47 is the server that runs cp-1, not worker-1."},
		{"a login to another server", func(t *testing.T) *reaching {
			return at(t, &fakeServer{access: "sudo", id: nodes.Identity{MachineID: "0123456789abcdef0123456789abcdef"}})
		}, "192.168.122.47 isn't the server that runs worker-1, going by the machine ID and system UUID its Node reports."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, servers := labServers(t)
			servers["192.168.122.47:22"] = tc.server(t)
			_, err := dialing(t, servers).Connect(t.Context(), labLogins())
			e := notConnected(t, err)
			if e.Reason != "Velrod needs to log in to each node as root, at the server that runs its Node." || len(e.Nodes) != 1 ||
				e.Nodes[0].Index != 0 || e.Nodes[0].Name != "worker-1" || !strings.HasPrefix(e.Nodes[0].Reason, tc.want) {
				t.Errorf("err = %+v, want worker-1's login to fail with %q", e, tc.want)
			}
		})
	}
}
