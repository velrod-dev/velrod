package clusters

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

func validNew() New {
	return New{
		Name:              "prod",
		KubernetesVersion: "1.37",
		ContainerRuntime:  RuntimeContainerd,
		CNI:               CNIFlannel,
		PodNetworkCIDR:    "10.244.0.0/16",
		ServiceCIDR:       "10.96.0.0/12",
		DNSDomain:         "cluster.local",
		Nodes: []nodes.New{
			{Role: nodes.RoleControlPlane, Name: "cp-1", Address: "10.0.0.1", SSHPort: 22, SSHUser: "root"},
			{Role: nodes.RoleWorker, Name: "worker-1", Address: "10.0.0.2", SSHPort: 22, SSHUser: "root"},
		},
	}
}

// fields returns the invalid fields err reports, failing the test if it isn't a *validation.Error.
func fields(t *testing.T, err error) []string {
	t.Helper()
	invalid, ok := errors.AsType[*validation.Error](err)
	if !ok {
		t.Fatalf("err = %v, want a *validation.Error", err)
	}
	var out []string
	for _, f := range invalid.Fields {
		out = append(out, f.Field)
	}
	return out
}

func TestNormalizeCanonicalizes(t *testing.T) {
	n := validNew()
	n.Name = " prod "
	n.PodNetworkCIDR = " 10.244.0.0/16 "
	n.DNSDomain = "Cluster.Local."
	n.ControlPlaneEndpoint = "K8s.Example.com:06443"
	n.Nodes[1].Address = "Worker1.Example.com"

	got, err := n.normalize()
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "prod" || got.DNSDomain != "cluster.local" || got.ControlPlaneEndpoint != "k8s.example.com:6443" ||
		got.podNetwork.String() != "10.244.0.0/16" || got.services.String() != "10.96.0.0/12" ||
		got.Nodes[1].Address != "worker1.example.com" {
		t.Fatalf("got %+v", got)
	}
}

func TestNormalizeKeepsTheNamesCase(t *testing.T) {
	for _, name := range []string{"Prod", "prod-EU_1.a", "7"} {
		n := validNew()
		n.Name = name
		if got, err := n.normalize(); err != nil || got.Name != name {
			t.Errorf("name %q: got %q, %v; want it kept as is", name, got.Name, err)
		}
	}
}

func TestNormalizeAcceptsEndpointWithoutPort(t *testing.T) {
	n := validNew()
	n.ControlPlaneEndpoint = "10.0.0.100"
	if got, err := n.normalize(); err != nil || got.ControlPlaneEndpoint != "10.0.0.100" {
		t.Fatalf("got %q, %v; want 10.0.0.100", got.ControlPlaneEndpoint, err)
	}
}

func TestNormalizeRejects(t *testing.T) {
	tests := []struct {
		name       string
		change     func(*New)
		wantFields []string
	}{
		{"name with a space", func(n *New) { n.Name = "my cluster" }, []string{"name"}},
		{"name starting with a dot", func(n *New) { n.Name = ".prod" }, []string{"name"}},
		{"name longer than 63 characters", func(n *New) { n.Name = strings.Repeat("a", 64) }, []string{"name"}},
		{"unmaintained Kubernetes version", func(n *New) { n.KubernetesVersion = "1.34" }, []string{"kubernetesVersion"}},
		{"unknown runtime", func(n *New) { n.ContainerRuntime = "docker" }, []string{"containerRuntime"}},
		{"unknown CNI", func(n *New) { n.CNI = "calico" }, []string{"cni"}},
		{"Pod network that isn't a CIDR", func(n *New) { n.PodNetworkCIDR = "10.244.0.0" }, []string{"podNetworkCidr"}},
		{"IPv6 Pod network", func(n *New) { n.PodNetworkCIDR = "fd00::/48" }, []string{"podNetworkCidr"}},
		{"Pod network with host bits", func(n *New) { n.PodNetworkCIDR = "10.244.1.0/16" }, []string{"podNetworkCidr"}},
		{"Pod network smaller than a node's share", func(n *New) { n.PodNetworkCIDR = "10.244.0.0/25" }, []string{"podNetworkCidr"}},
		{"Pod network too small for every node", func(n *New) { n.PodNetworkCIDR = "10.244.0.0/24" }, []string{"podNetworkCidr"}},
		{"Service network overlapping Pods", func(n *New) { n.ServiceCIDR = "10.244.128.0/20" }, []string{"serviceCidr"}},
		{"DNS domain with an underscore", func(n *New) { n.DNSDomain = "cluster_local" }, []string{"dnsDomain"}},
		{"endpoint with a scheme", func(n *New) { n.ControlPlaneEndpoint = "https://k8s.example.com" }, []string{"controlPlaneEndpoint"}},
		{"endpoint with a bad port", func(n *New) { n.ControlPlaneEndpoint = "k8s.example.com:70000" }, []string{"controlPlaneEndpoint"}},
		{"no control plane", func(n *New) { n.Nodes[0].Role = nodes.RoleWorker }, []string{"nodes"}},
		{"two control planes", func(n *New) { n.Nodes[1].Role = nodes.RoleControlPlane }, []string{"nodes"}},
		{"invalid node", func(n *New) { n.Nodes[1].SSHPort = 0 }, []string{"nodes[1].sshPort"}},
		{"node name used twice", func(n *New) { n.Nodes[1].Name = "cp-1" }, []string{"nodes[1].name"}},
		{"SSH endpoint used twice", func(n *New) { n.Nodes[1].Address = "10.0.0.1" }, []string{"nodes[1].address"}},
		{"node inside the Pod network", func(n *New) { n.Nodes[1].Address = "10.244.3.7" }, []string{"nodes[1].address"}},
		{"internal IP inside the Service network", func(n *New) { n.Nodes[0].InternalIP = "10.96.0.10" }, []string{"nodes[0].internalIp"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := validNew()
			tt.change(&n)
			_, err := n.normalize()
			if got := fields(t, err); !slices.Equal(got, tt.wantFields) {
				t.Fatalf("fields = %v, want %v", got, tt.wantFields)
			}
		})
	}
}

func TestNormalizeSuggestsTheNetworkAddress(t *testing.T) {
	n := validNew()
	n.PodNetworkCIDR = "10.244.1.0/16"
	_, err := n.normalize()
	invalid, _ := errors.AsType[*validation.Error](err)
	if invalid == nil || !strings.Contains(invalid.Fields[0].Message, "10.244.0.0/16") {
		t.Fatalf("err = %v, want it to suggest 10.244.0.0/16", err)
	}
}

func TestNormalizeReportsEveryProblemAtOnce(t *testing.T) {
	_, err := New{Nodes: []nodes.New{{}}}.normalize()
	want := []string{
		"name", "kubernetesVersion", "containerRuntime", "cni", "podNetworkCidr", "serviceCidr", "dnsDomain",
		"nodes", "nodes[0].role", "nodes[0].name", "nodes[0].address", "nodes[0].sshPort", "nodes[0].sshUser",
	}
	if got := fields(t, err); !slices.Equal(got, want) {
		t.Fatalf("fields = %v, want %v", got, want)
	}
}

func TestCheckNodesChecksAsCreateDoes(t *testing.T) {
	list := validNew().Nodes
	list[1].Address = " Worker1.Example.com "
	got, err := CheckNodes(list)
	if err != nil || got[1].Address != "worker1.example.com" {
		t.Fatalf("CheckNodes = %+v, %v; want the nodes normalized", got, err)
	}
	list[1].Role, list[1].SSHPort = nodes.RoleControlPlane, 0
	_, err = CheckNodes(list)
	if got, want := fields(t, err), []string{"nodes", "nodes[1].sshPort"}; !slices.Equal(got, want) {
		t.Errorf("fields = %v, want %v", got, want)
	}
}
