package setup

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

const (
	// The kubeconfig the kubelet joins with, which lets kubectl read the node's own object on a worker
	kubeletConf = "/etc/kubernetes/kubelet.conf"

	// A join token lasts this long, past which it can't add a node, should Velrod not get to delete it
	joinTokenTTL = "1h"
)

// spreadTimeout is how long CoreDNS has to spread over the nodes once workers join
const spreadTimeout = 5 * time.Minute

// controlPlane is a run's control plane, as its workers see it: they wait for its stages to be done, then join the
// cluster through it, with a bootstrap token it creates for them (kubernetes.io/docs/reference/setup-tools/kubeadm/
// kubeadm-token, checked 2026-12-06).
type controlPlane struct {
	node    nodes.Node
	connect func(ctx context.Context) (*node, error)
	ready   chan struct{}
	// up says whether the control plane got through its stages, once ready is closed
	up bool

	mu   sync.Mutex
	conn *node
	join *joinCommand
}

func newControlPlane(n nodes.Node, connect func(ctx context.Context) (*node, error)) *controlPlane {
	return &controlPlane{node: n, connect: connect, ready: make(chan struct{})}
}

// done says the control plane's stages are over, and whether it got through them.
func (cp *controlPlane) done(up bool) {
	cp.up = up
	close(cp.ready)
}

// wait waits for the control plane's stages, and returns an error if it didn't get through them.
func (cp *controlPlane) wait(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-cp.ready:
	}
	if !cp.up {
		return fmt.Errorf("the control plane, %s, isn't set up, so this node can't join the cluster", cp.node.Name)
	}
	return nil
}

// joinCommand is what joining the cluster takes: its API server, a bootstrap token, and the hash of its CA's public
// key, which pins the control plane the node joins.
type joinCommand struct {
	endpoint, token, caCertHash string
}

// command creates the workers' bootstrap token on the control plane the first time it's asked, and returns what
// joining with it takes. The token stays out of the log: anyone holding it could join a node.
func (cp *controlPlane) command(ctx context.Context) (joinCommand, error) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if cp.join != nil {
		return *cp.join, nil
	}
	if err := cp.login(ctx); err != nil {
		return joinCommand{}, fmt.Errorf("couldn't log in to %s for a join token: %w", cp.node.Name, err)
	}
	out, ok, err := cp.conn.read(ctx, "kubeadm token create --ttl "+joinTokenTTL+" --description 'Velrod joins the workers with it' --print-join-command")
	if err != nil {
		return joinCommand{}, err
	}
	join, parsed := parseJoinCommand(out)
	if !ok || !parsed {
		return joinCommand{}, fmt.Errorf("couldn't create a join token on %s", cp.node.Name)
	}
	cp.conn.log(runlog.Info, fmt.Sprintf("Created a join token for the workers, which lasts %s at most: Velrod deletes it once they've joined.", joinTokenTTL))
	cp.join = &join
	return join, nil
}

// login logs in to the control plane the first time it's needed, and keeps the login for the run; the caller holds mu.
func (cp *controlPlane) login(ctx context.Context) error {
	if cp.conn != nil {
		return nil
	}
	conn, err := cp.connect(ctx)
	if err != nil {
		return err
	}
	cp.conn = conn
	return nil
}

// releaseVersionRe matches a Kubernetes release as the API server reports it, like v1.37.3
var releaseVersionRe = regexp.MustCompile(`^v(\d+\.\d+\.\d+)$`)

// serverVersion is the version the API server runs, like 1.37.3, which a node joining on its own installs Kubernetes
// at, since the kubelet must not be newer than the API server (kubernetes.io/releases/version-skew-policy, checked
// 2026-12-08).
func (cp *controlPlane) serverVersion(ctx context.Context) (string, error) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if err := cp.login(ctx); err != nil {
		return "", fmt.Errorf("couldn't log in to %s for the API server's version: %w", cp.node.Name, err)
	}
	// With what kubectl says when it fails, which is on its last line
	out, ok, err := cp.conn.read(ctx, kubectl+" get --raw /version 2>&1")
	if err != nil {
		return "", err
	}
	var v struct {
		GitVersion string `json:"gitVersion"`
	}
	if !ok || json.Unmarshal([]byte(out), &v) != nil || !releaseVersionRe.MatchString(v.GitVersion) {
		return "", fmt.Errorf("couldn't read the API server's version on %s: %s", cp.node.Name, lastLine(out))
	}
	return strings.TrimPrefix(v.GitVersion, "v"), nil
}

// nodeCount is how many nodes the API server has.
func (cp *controlPlane) nodeCount(ctx context.Context) (int, error) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if err := cp.login(ctx); err != nil {
		return 0, err
	}
	out, ok, err := cp.conn.read(ctx, kubectl+" get --raw /api/v1/nodes")
	if err != nil {
		return 0, err
	}
	var list struct {
		Items []json.RawMessage `json:"items"`
	}
	if !ok || json.Unmarshal([]byte(out), &list) != nil {
		return 0, fmt.Errorf("couldn't read the cluster's nodes on %s", cp.node.Name)
	}
	return len(list.Items), nil
}

// parseJoinCommand reads what kubeadm token create --print-join-command prints, as
// "kubeadm join 10.0.0.1:6443 --token abcdef.0123456789abcdef --discovery-token-ca-cert-hash sha256:...".
func parseJoinCommand(out string) (joinCommand, bool) {
	fields := strings.Fields(out)
	if len(fields) < 3 || fields[0] != "kubeadm" || fields[1] != "join" {
		return joinCommand{}, false
	}
	j := joinCommand{endpoint: fields[2]}
	for i := 3; i+1 < len(fields); i++ {
		switch fields[i] {
		case "--token":
			j.token = fields[i+1]
		case "--discovery-token-ca-cert-hash":
			j.caCertHash = fields[i+1]
		}
	}
	return j, j.token != "" && strings.HasPrefix(j.caCertHash, "sha256:")
}

// finish deletes the join token, once the workers no longer need it, and rebalances CoreDNS across the cluster's
// nodes, which it's given the number of, since its Pods all start on the control plane (kubernetes.io/docs/tasks/
// administer-cluster/kubeadm/adding-linux-nodes, checked 2026-12-06). Rebalancing is a nicety: if it fails, the log
// says so, and setup goes on; when the worker is stopping, the next try does it.
func (cp *controlPlane) finish(ctx context.Context, nodes int) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if cp.conn == nil {
		return
	}
	defer cp.conn.close()
	if cp.join != nil {
		id, _, _ := strings.Cut(cp.join.token, ".")
		// Even when the worker is stopping, which waits for it a little
		del, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		err := cp.conn.change(del, "kubeadm token delete "+id, "")
		cancel()
		if err != nil {
			cp.conn.log(runlog.Warning, fmt.Sprintf("Velrod couldn't delete the workers' join token, which expires in %s anyway: %s", joinTokenTTL, sentence(err)))
		}
	}
	// Stopping, the next try rebalances
	if nodes < 2 || ctx.Err() != nil {
		return
	}
	cp.conn.log(runlog.Info, "Rebalancing CoreDNS across the nodes, now that workers have joined.")
	if err := cp.conn.rebalanceCoreDNS(ctx, nodes); err != nil {
		cp.conn.log(runlog.Warning, "CoreDNS didn't finish rebalancing across the nodes, and keeps running where it is: "+sentence(err))
	}
}

// rebalanceCoreDNS spreads CoreDNS's Pods over as many of the nodes as it can, one at a time: it deletes one on the
// node that runs the most, and its replacement goes to a node without one, as CoreDNS prefers. kubeadm's docs restart
// its Deployment instead, but Pods that are stopping still count toward that preference, so a restart moves every Pod
// off the node they all started on, to the next one.
func (n *node) rebalanceCoreDNS(ctx context.Context, nodes int) error {
	deadline := time.Now().Add(spreadTimeout)
	want := 0
	for moved := 0; ; moved++ {
		if err := waitFor(ctx, time.Until(deadline), func() (string, error) { return n.coreDNSNotReady(ctx, want) }); err != nil {
			return err
		}
		pods, _, err := n.coreDNSPods(ctx)
		if err != nil {
			return err
		}
		want = len(pods)
		on := map[string][]string{}
		for _, p := range pods {
			on[p.Spec.NodeName] = append(on[p.Spec.NodeName], p.Metadata.Name)
		}
		names := slices.Sorted(maps.Keys(on))
		if len(on) >= min(len(pods), nodes) {
			n.log(runlog.Info, fmt.Sprintf("CoreDNS runs on %s.", joinAnd(names)))
			return nil
		}
		if moved == len(pods) {
			return fmt.Errorf("its Pods still run on just %s after %d moves", joinAnd(names), moved)
		}
		crowded := slices.MaxFunc(names, func(a, b string) int { return cmp.Compare(len(on[a]), len(on[b])) })
		n.log(runlog.Info, fmt.Sprintf("Moving one of the %d CoreDNS Pods on %s to a node without one.", len(on[crowded]), crowded))
		if err := n.change(ctx, kubectl+" -n kube-system delete pod "+shellQuote(slices.Min(on[crowded]))+" --wait=false", ""); err != nil {
			return err
		}
	}
}

// joinCluster joins the node to the cluster with kubeadm join, and waits for it to be Ready. It returns what it
// changed, including on failure.
func joinCluster(ctx context.Context, r stageRun) ([]Change, error) {
	s := &stageChanges{node: r.conn, suffix: ".velrod-" + r.runID.String()[:8]}
	err := s.joinCluster(ctx, r.cluster, r.node, r.controlPlane)
	return s.changes, err
}

func (s *stageChanges) joinCluster(ctx context.Context, c clusters.Cluster, n nodes.Node, cp *controlPlane) error {
	socket := criSocket(c)
	// The checks found no Kubernetes here before setup, so anything kubeadm left is from an earlier try of this stage
	if left, err := s.existing(ctx, []string{kubeletConf, "/etc/kubernetes/pki/ca.crt"}); err != nil {
		return err
	} else if len(left) > 0 {
		s.log(runlog.Info, "kubeadm join ran here on an earlier try that didn't finish, so Velrod resets the node and runs it again.")
		if err := s.change(ctx, "kubeadm reset --force --cri-socket "+socket+" --cleanup-tmp-dir", ""); err != nil {
			return err
		}
	}
	version, err := s.kubeadmVersion(ctx)
	if err != nil {
		return err
	}
	join, err := cp.command(ctx)
	if err != nil {
		return err
	}

	change, err := s.baseline(ctx, ChangeJoin, socket, version)
	if err != nil {
		return err
	}
	change.Name = join.endpoint
	s.changes = append(s.changes, change)
	recorded := len(s.changes) - 1

	config := joinConfig(n, socket, join)
	s.log(runlog.Info, fmt.Sprintf("Joining the cluster at %s with kubeadm join, at Kubernetes %s, from this config:", join.endpoint, version))
	for line := range strings.SplitSeq(strings.TrimRight(strings.Replace(config, join.token, "<withheld>", 1), "\n"), "\n") {
		s.log(runlog.Info, "  "+line)
	}
	if err := s.change(ctx, "kubeadm join --config /dev/stdin", config); err != nil {
		return err
	}
	s.changes[recorded].Partial = false

	s.log(runlog.Info, fmt.Sprintf("Waiting for %s to be Ready, with no taint keeping Pods off it.", n.Name))
	if err := waitFor(ctx, networkTimeout, func() (string, error) { return s.nodeNotReady(ctx, n.Name) }); err != nil {
		return fmt.Errorf("the node wasn't ready for Pods in time after kubeadm join: %w; journalctl -u kubelet on it, or kubectl describe node %s on the control plane, says why", err, n.Name)
	}
	s.log(runlog.Info, fmt.Sprintf("%s is Ready, with no taint keeping Pods off it.", n.Name))

	// Which server runs the Node, so removing the node later takes only its own Node, should another server take its name
	id, err := s.nodeIdentity(ctx, n.Name)
	if err != nil {
		return err
	}
	if id.machineID == "" {
		s.log(runlog.Info, fmt.Sprintf("Velrod couldn't read which server runs %s's Node: removing it later asks the server itself.", n.Name))
		return nil
	}
	s.changes[recorded].MachineID, s.changes[recorded].SystemUUID = id.machineID, id.systemUUID
	s.log(runlog.Info, fmt.Sprintf("Its Node runs on the server with machine ID %s, so removing %s later takes only this Node.", id.machineID, n.Name))
	return nil
}

// identity is the server behind a Node, as its kubelet reports it in the Node's status: the server's machine ID, and
// the system UUID its firmware gives it, which tells apart cloned servers that share a machine ID.
type identity struct{ machineID, systemUUID string }

// same says whether a and b are one server. Both need a machine ID; system UUIDs count only when both have one, as a
// server without firmware tables has none.
func (a identity) same(b identity) bool {
	norm := func(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
	if norm(a.machineID) == "" || norm(a.machineID) != norm(b.machineID) {
		return false
	}
	return norm(a.systemUUID) == "" || norm(b.systemUUID) == "" || norm(a.systemUUID) == norm(b.systemUUID)
}

// kubeNode is the part of a Node that says which server runs it.
type kubeNode struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Status struct {
		NodeInfo struct {
			MachineID  string `json:"machineID"`
			SystemUUID string `json:"systemUUID"`
		} `json:"nodeInfo"`
	} `json:"status"`
}

func (k kubeNode) identity() identity {
	return identity{k.Status.NodeInfo.MachineID, k.Status.NodeInfo.SystemUUID}
}

// nodeIdentity reads which server runs the node's Node, as the API server reports it to the node's own kubelet; it's
// empty when that can't be read.
func (s *stageChanges) nodeIdentity(ctx context.Context, name string) (identity, error) {
	out, ok, err := s.read(ctx, "kubectl --kubeconfig "+kubeletConf+" --cache-dir /dev/null --request-timeout 10s get --raw "+shellQuote("/api/v1/nodes/"+name))
	if err != nil || !ok {
		return identity{}, err
	}
	var k kubeNode
	if json.Unmarshal([]byte(out), &k) != nil {
		return identity{}, nil
	}
	return k.identity(), nil
}

// joinConfig is kubeadm join's config for the node, in kubeadm's v1beta4 API, with the token in it rather than on the
// command line, which the log shows (kubernetes.io/docs/reference/config-api/kubeadm-config.v1beta4, checked
// 2026-12-06).
func joinConfig(n nodes.Node, socket string, join joinCommand) string {
	var b strings.Builder
	b.WriteString("apiVersion: kubeadm.k8s.io/v1beta4\nkind: JoinConfiguration\ndiscovery:\n  bootstrapToken:\n")
	fmt.Fprintf(&b, "    apiServerEndpoint: %q\n    token: %q\n    caCertHashes:\n      - %q\n", join.endpoint, join.token, join.caCertHash)
	fmt.Fprintf(&b, "nodeRegistration:\n  name: %q\n  criSocket: %q\n", n.Name, socket)
	if n.InternalIP.IsValid() {
		fmt.Fprintf(&b, "  kubeletExtraArgs:\n    - name: node-ip\n      value: %q\n", n.InternalIP)
	}
	return b.String()
}

// nodeNotReady says what keeps the node from running Pods yet, as the API server reports it to the node's own kubelet:
// not being Ready, then a taint that keeps Pods off it, such as Cilium's until its agent on the node is ready, which
// would leave CoreDNS's Pods where they are when it's rebalanced.
func (s *stageChanges) nodeNotReady(ctx context.Context, name string) (string, error) {
	out, ok, err := s.read(ctx, "kubectl --kubeconfig "+kubeletConf+" --cache-dir /dev/null --request-timeout 10s get --raw "+shellQuote("/api/v1/nodes/"+name))
	if err != nil {
		return "", err
	}
	if !ok {
		return "the API server doesn't answer the node", nil
	}
	var node struct {
		podStatus
		Spec struct {
			Taints []struct {
				Key    string `json:"key"`
				Effect string `json:"effect"`
			} `json:"taints"`
		} `json:"spec"`
	}
	if err := json.Unmarshal([]byte(out), &node); err != nil {
		return "", fmt.Errorf("couldn't read %s from the API server: %w", name, err)
	}
	if !node.ready() {
		return name + " isn't Ready", nil
	}
	var taints []string
	for _, t := range node.Spec.Taints {
		if t.Effect == "NoSchedule" || t.Effect == "NoExecute" {
			taints = append(taints, t.Key)
		}
	}
	switch len(taints) {
	case 0:
		return "", nil
	case 1:
		return fmt.Sprintf("%s is Ready, but its taint %s keeps Pods off it", name, taints[0]), nil
	}
	return fmt.Sprintf("%s is Ready, but its taints %s keep Pods off it", name, joinAnd(taints)), nil
}
