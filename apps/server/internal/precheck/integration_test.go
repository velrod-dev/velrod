package precheck

import (
	"cmp"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
)

// realNodes reads the servers named in VELROD_TEST_NODES, as comma-separated
// role:name=user@host:port[/internal-ip] entries, and the private key at VELROD_TEST_SSH_KEY that
// logs in to them. VELROD_TEST_CNI picks flannel (the default) or cilium.
func realNodes(t *testing.T) (ssh.Signer, clusters.CNI, []nodes.New) {
	t.Helper()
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
	var list []nodes.New
	for entry := range strings.SplitSeq(spec, ",") {
		roleName, login, _ := strings.Cut(entry, "=")
		role, name, _ := strings.Cut(roleName, ":")
		user, hostPort, _ := strings.Cut(login, "@")
		host, portIP, _ := strings.Cut(hostPort, ":")
		port, internalIP, _ := strings.Cut(portIP, "/")
		p, _ := strconv.Atoi(port)
		list = append(list, nodes.New{Role: nodes.Role(role), Name: name, Address: host, SSHPort: p, SSHUser: user, InternalIP: internalIP})
	}
	return signer, clusters.CNI(cmp.Or(os.Getenv("VELROD_TEST_CNI"), string(clusters.CNIFlannel))), list
}

func logResults(t *testing.T, c clusters.Cluster, nodeResults []NodeResults) {
	t.Helper()
	for _, nr := range nodeResults {
		for _, n := range c.Nodes {
			if n.ID == nr.NodeID {
				t.Logf("%s (%s, %s@%s:%d)", n.Name, n.Role, n.SSHUser, n.Address, n.SSHPort)
			}
		}
		for _, r := range nr.Results {
			t.Logf("  %-8s %-20s %s", r.Status, r.Title, r.Message)
		}
	}
}

func TestCheckNodesOnRealServers(t *testing.T) {
	signer, cni, list := realNodes(t)
	c := clusters.Cluster{
		ID: uuid.New(), Name: "test", KubernetesVersion: "1.37", ContainerRuntime: clusters.RuntimeContainerd, CNI: cni,
		PodNetworkCIDR: netip.MustParsePrefix("10.244.0.0/16"), ServiceCIDR: netip.MustParsePrefix("10.96.0.0/12"),
	}
	for _, n := range list {
		ip, _ := netip.ParseAddr(n.InternalIP)
		c.Nodes = append(c.Nodes, nodes.Node{ID: uuid.New(), Role: n.Role, Name: n.Name, Address: n.Address, SSHPort: n.SSHPort, SSHUser: n.SSHUser, InternalIP: ip})
	}

	var all []NodeResults
	for i, report := range CheckNodes(t.Context(), signer, c, nil, nil) {
		all = append(all, NodeResults{NodeID: report.NodeID, Results: report.Results})
		if report.HostKey == nil {
			t.Errorf("%s: no host key recorded", c.Nodes[i].Name)
		}
		if len(report.Results) < 3 {
			t.Errorf("%s: the checks stopped after login", c.Nodes[i].Name)
		}
	}
	logResults(t, c, all)
}

// TestWorkerOnRealServers runs the worker against real servers and a real database: it records each
// server's host key on the first run, logs in with it on the next, and refuses a changed one.
func TestWorkerOnRealServers(t *testing.T) {
	signer, _, list := realNodes(t)
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	c := createCluster(t, pool, "test", list...)
	next := work(t, pool, NewWorker(NewStore(pool, nil), clusters.NewStore(pool), signerFunc(func() (ssh.Signer, error) { return signer, nil })))

	check := func(name string) Run {
		t.Helper()
		if _, err := store.Start(ctx, c.ID); err != nil {
			t.Fatal(err)
		}
		if kind := next(); kind != river.EventKindJobCompleted {
			t.Fatalf("%s: job ended as %s", name, kind)
		}
		run, err := store.Latest(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		if run.Status != RunDone || len(run.Nodes) != len(c.Nodes) {
			t.Fatalf("%s: run %s with %d nodes", name, run.Status, len(run.Nodes))
		}
		t.Logf("%s: %s in %s", name, run.Status, run.FinishedAt.Sub(run.StartedAt).Round(1e6))
		return run
	}

	first := check("first run")
	logResults(t, c, first.Nodes)
	keys, err := nodes.HostKeys(ctx, pool, c.ID)
	if err != nil || len(keys) != len(c.Nodes) {
		t.Fatalf("recorded %d host keys, %v; want one per node", len(keys), err)
	}

	second := check("second run, with the recorded keys")
	for i, nr := range second.Nodes {
		if r := nr.Results[0]; r.Status != Passed {
			t.Errorf("%s: login %s, %q", c.Nodes[i].Name, r.Status, r.Message)
		}
	}

	// As if the first node had been replaced by another server at the same address
	if _, err := pool.Exec(ctx, `UPDATE nodes SET ssh_host_key = $2 WHERE id = $1`, c.Nodes[0].ID,
		strings.TrimSpace(string(ssh.MarshalAuthorizedKey(newSigner(t).PublicKey())))); err != nil {
		t.Fatal(err)
	}
	third := check("third run, with a changed host key")
	results := third.Nodes[0].Results
	if results[0].Status != Failed || !strings.Contains(results[0].Message, "host key has changed") || len(results) != 1 {
		t.Errorf("%s: %+v; want only a failed login", c.Nodes[0].Name, results)
	} else {
		t.Logf("%s: %s", c.Nodes[0].Name, results[0].Message)
	}
}
