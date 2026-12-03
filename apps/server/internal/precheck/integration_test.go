package precheck

import (
	"cmp"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"

	"github.com/darseen/velrod/apps/server/internal/clusters"
	"github.com/darseen/velrod/apps/server/internal/nodes"
)

// TestRunOnRealNodes runs the checks on servers named in VELROD_TEST_NODES, as comma-separated
// role:name=user@host:port[/internal-ip] entries, logging in with the private key at VELROD_TEST_SSH_KEY.
// VELROD_TEST_CNI picks flannel (the default) or cilium.
func TestRunOnRealNodes(t *testing.T) {
	spec, keyPath := os.Getenv("VELROD_TEST_NODES"), os.Getenv("VELROD_TEST_SSH_KEY")
	if spec == "" || keyPath == "" {
		t.Skip("set VELROD_TEST_NODES and VELROD_TEST_SSH_KEY to run against real servers")
	}
	pem, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.ParsePrivateKey(pem)
	if err != nil {
		t.Fatal(err)
	}

	c := clusters.Cluster{
		ID:                uuid.New(),
		Name:              "test",
		KubernetesVersion: "1.37",
		ContainerRuntime:  clusters.RuntimeContainerd,
		CNI:               clusters.CNI(cmp.Or(os.Getenv("VELROD_TEST_CNI"), string(clusters.CNIFlannel))),
		PodNetworkCIDR:    netip.MustParsePrefix("10.244.0.0/16"),
		ServiceCIDR:       netip.MustParsePrefix("10.96.0.0/12"),
	}
	for entry := range strings.SplitSeq(spec, ",") {
		roleName, login, _ := strings.Cut(entry, "=")
		role, name, _ := strings.Cut(roleName, ":")
		user, hostPort, _ := strings.Cut(login, "@")
		host, portIP, _ := strings.Cut(hostPort, ":")
		port, internalIP, _ := strings.Cut(portIP, "/")
		p, _ := strconv.Atoi(port)
		ip, _ := netip.ParseAddr(internalIP)
		c.Nodes = append(c.Nodes, nodes.Node{ID: uuid.New(), Role: nodes.Role(role), Name: name, Address: host, SSHPort: p, SSHUser: user, InternalIP: ip})
	}

	for i, report := range Run(t.Context(), signer, c, nil) {
		n := c.Nodes[i]
		t.Logf("%s (%s, %s@%s:%d)", n.Name, n.Role, n.SSHUser, n.Address, n.SSHPort)
		for _, r := range report.Results {
			t.Logf("  %-8s %-20s %s", r.Status, r.Title, r.Message)
		}
		if report.HostKey == nil {
			t.Errorf("%s: no host key recorded", n.Name)
		}
		if len(report.Results) < 3 {
			t.Errorf("%s: the checks stopped after login", n.Name)
		}
	}
}

