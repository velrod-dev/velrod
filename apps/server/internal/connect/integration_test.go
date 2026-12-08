package connect

import (
	"net"
	"os"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

// TestReadOnRealServers reads the cluster of each server in VELROD_TEST_CONNECT, as comma-separated user@host:port
// entries, logged in with the private key at VELROD_TEST_SSH_KEY, and logs what it found or why it couldn't read it.
func TestReadOnRealServers(t *testing.T) {
	spec, keyPath := os.Getenv("VELROD_TEST_CONNECT"), os.Getenv("VELROD_TEST_SSH_KEY")
	if spec == "" || keyPath == "" {
		t.Skip("set VELROD_TEST_CONNECT and VELROD_TEST_SSH_KEY to run against real servers")
	}
	pem, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.ParsePrivateKey(pem)
	if err != nil {
		t.Fatal(err)
	}
	for entry := range strings.SplitSeq(spec, ",") {
		t.Run(entry, func(t *testing.T) {
			user, hostPort, _ := strings.Cut(entry, "@")
			host, port, err := net.SplitHostPort(hostPort)
			if err != nil {
				t.Fatal(err)
			}
			p, _ := strconv.Atoi(port)
			client, err := remote.Dial(t.Context(), remote.Target{Address: host, Port: p, User: user}, signer, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			f, err := Read(t.Context(), client, user == "root")
			if err != nil {
				t.Logf("couldn't read it: %v", err)
				return
			}
			t.Logf("%s, Kubernetes %s (%s), %s, %s, Pods %s, Services %s, DNS %s, endpoint %q, workloads on the control plane %v",
				f.Name, f.KubernetesVersion, f.Release, f.ContainerRuntime, f.CNI, f.PodNetworkCIDR, f.ServiceCIDR, f.DNSDomain,
				f.ControlPlaneEndpoint, f.ScheduleOnControlPlane)
			for _, n := range f.Nodes {
				t.Logf("  %-14s %-8s %-15s ready=%v machine=%s", n.Role, n.Name, n.InternalIP, n.Ready, n.MachineID)
			}
			for _, problem := range f.Problems {
				t.Logf("  problem: %s", problem)
			}
		})
	}
}
