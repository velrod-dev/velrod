package precheck

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

// clusterView is what a control plane says of its cluster, for a node that joins it.
type clusterView struct {
	// endpoint is the API server's host and port, the server of the control plane's admin.conf, which kubeadm token
	// create --print-join-command gives a node to join through, and kubeadm join's discovery and TLS bootstrap then
	// connect to (kubernetes/kubernetes cmd/kubeadm/app/cmd/util/join.go and discovery/token, checked 2026-12-07)
	endpoint string
	// nodes are the cluster's Nodes, by name, and whether each is Ready
	nodes map[string]bool
}

// readClusterScript prints the API server's address, then a line for each Node: its name, and its Ready condition's
// status. kubectl gets no cache directory, since the checks change nothing.
const readClusterScript = `set -eo pipefail
k='kubectl --kubeconfig /etc/kubernetes/admin.conf --cache-dir /dev/null --request-timeout 10s'
$k config view --minify -o 'jsonpath={.clusters[0].cluster.server}'
echo
$k get nodes -o 'jsonpath={range .items[*]}{.metadata.name}{" "}{.status.conditions[?(@.type=="Ready")].status}{"\n"}{end}'
`

// readCluster reads the API server's address and the cluster's Nodes on a control plane, as root.
func readCluster(ctx context.Context, client runner, root bool) (clusterView, error) {
	cmd := "bash -s"
	if !root {
		cmd = "sudo -n " + cmd
	}
	out, err := client.Run(ctx, cmd, strings.NewReader(readClusterScript))
	if err != nil {
		return clusterView{}, err
	}
	if out.ExitCode != 0 {
		return clusterView{}, fmt.Errorf("kubectl exited with status %d: %s", out.ExitCode, lastLine(out.Stderr))
	}
	return parseCluster(out.Stdout)
}

// lastLine is the last line of out that isn't blank, where kubectl says what went wrong after logging what it tried.
func lastLine(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

func parseCluster(out []byte) (clusterView, error) {
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	if !sc.Scan() {
		return clusterView{}, errors.New("kubectl printed nothing")
	}
	server := strings.TrimSpace(sc.Text())
	u, err := url.Parse(server)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return clusterView{}, fmt.Errorf("admin.conf names no API server Velrod can read: %q", server)
	}
	view := clusterView{endpoint: u.Host, nodes: map[string]bool{}}
	if u.Port() == "" {
		view.endpoint = net.JoinHostPort(u.Hostname(), "443")
	}
	for sc.Scan() {
		name, ready, _ := strings.Cut(strings.TrimSpace(sc.Text()), " ")
		if name != "" {
			view.nodes[name] = ready == "True"
		}
	}
	return view, sc.Err()
}

// reachTimeout is how long the node waits for the API server to accept a connection
const reachTimeout = "5"

// joinChecks checks what joining the cluster takes, as its control plane cpNode, read as cp, tells it: that node n
// reaches the API server, logging in to it again for that, pinned to hostKey, the key its checks saw; and that no Node
// in the cluster has its name.
func joinChecks(ctx context.Context, signer ssh.Signer, n, cpNode nodes.Node, hostKey ssh.PublicKey, cp peer, log Logger) []Result {
	if cp.cluster == nil {
		return unreadCluster(cpNode, n.Name, cp.unread)
	}
	view := *cp.cluster
	log(n.ID, LevelInfo, fmt.Sprintf("Connecting to the API server, at %s.", view.endpoint))
	unreachable, err := reachFrom(ctx, signer, n, hostKey, view.endpoint)
	return []Result{checkAPIServer(view.endpoint, unreachable, err), checkNodeName(view, n.Name)}
}

// reachFrom logs in to n, pinned to hostKey, and reaches endpoint from it, as reach does.
func reachFrom(ctx context.Context, signer ssh.Signer, n nodes.Node, hostKey ssh.PublicKey, endpoint string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, nodeTimeout)
	defer cancel()
	client, err := remote.Dial(ctx, remote.Target{Address: n.Address, Port: n.SSHPort, User: n.SSHUser}, signer, hostKey)
	if err != nil {
		return "", err
	}
	defer client.Close()
	return reach(ctx, client, endpoint)
}

// reach connects to endpoint, a host and port, from the node, as kubeadm join will, and returns why it can't; empty
// when it can.
func reach(ctx context.Context, client runner, endpoint string) (string, error) {
	host, port, err := net.SplitHostPort(endpoint)
	if err != nil {
		return "", err
	}
	out, err := client.Run(ctx, "timeout "+reachTimeout+" bash -c "+shellQuote(`exec 3<>"/dev/tcp/$1/$2"`)+" _ "+shellQuote(host)+" "+shellQuote(port), nil)
	switch {
	case err != nil:
		return "", err
	case out.ExitCode == 0:
		return "", nil
	// timeout(1) exits 124 when the time runs out
	case out.ExitCode == 124:
		return "it didn't answer within " + reachTimeout + " seconds", nil
	}
	// bash says why on its first line, last, as in "_: connect: Connection refused"
	first, _, _ := strings.Cut(strings.TrimSpace(string(out.Stderr)), "\n")
	if i := strings.LastIndex(first, ": "); i >= 0 && i+2 < len(first) {
		why := first[i+2:]
		return strings.ToLower(why[:1]) + why[1:], nil
	}
	return "the connection failed", nil
}

// checkAPIServer says whether the node reaches the API server it joins the cluster through, from what reach found.
func checkAPIServer(endpoint, unreachable string, err error) Result {
	const id, title = "api-server", "API server"
	switch {
	case err != nil:
		return result(id, title, Failed, "Couldn't try to reach the API server, at %s, from this server: %v.", endpoint, err)
	case unreachable != "":
		host, port, _ := net.SplitHostPort(endpoint)
		return result(id, title, Failed, "Can't reach the API server, at %s: %s. The node joins the cluster through it, so let this server connect to %s "+
			"on TCP port %s, through any firewall between them, then check again.", endpoint, unreachable, host, port)
	}
	return result(id, title, Passed, "Reaches the API server, at %s, which the node joins the cluster through.", endpoint)
}

// checkNodeName says whether a Node in the cluster has the name the node joins under, which kubeadm join gives it.
func checkNodeName(view clusterView, name string) Result {
	const id, title = "node-name", "Node name"
	ready, taken := view.nodes[name]
	switch {
	case !taken:
		return result(id, title, Passed, "No node in the cluster is named %s.", name)
	// kubeadm join stops only for a Ready one (cmd/kubeadm/app/cmd/phases/join/kubelet.go, checked 2026-12-07)
	case ready:
		return result(id, title, Failed, "A node named %s is in the cluster already, and Ready, so kubeadm join would refuse to join this server. "+
			"Use another name for this server, or, if that node is no longer needed, drain it and delete it with kubectl delete node %s, then check again.", name, name)
	}
	// The kubelet takes over a Node that exists, refreshing only its default labels (pkg/kubelet/kubelet_node_status.go, checked 2026-12-07)
	return result(id, title, Failed, "A node named %s is in the cluster already, though not Ready: perhaps a server that's gone. This server would take its place, "+
		"keeping its labels and taints, rather than join as a new node. Use another name for this server, or, if that node is no longer needed, "+
		"delete it with kubectl delete node %s, then check again.", name, name)
}

// unreadCluster is the join checks' results when Velrod couldn't read the cluster from cp, its control plane, for why,
// in a sentence about cp.
func unreadCluster(cp nodes.Node, name, why string) []Result {
	return []Result{
		result("api-server", "API server", Failed, "Couldn't read the address of the API server, which the node joins the cluster through, from %s, the control plane. %s",
			cp.Name, why),
		result("node-name", "Node name", Failed, "Couldn't read the cluster's nodes from %s, so Velrod can't tell whether one is named %s already.", cp.Name, name),
	}
}
