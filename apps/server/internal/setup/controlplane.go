package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

const (
	// The runtimes' CRI sockets, as kubeadm names them (kubernetes.io/docs/setup/production-environment/container-runtimes, checked 2026-12-05)
	containerdSocket = "unix:///var/run/containerd/containerd.sock"
	crioSocket       = "unix:///var/run/crio/crio.sock"

	// The admin kubeconfig kubeadm init writes, which kubectl uses on the node, keeping no cache in root's home
	adminConf = "/etc/kubernetes/admin.conf"
	kubectl   = "kubectl --kubeconfig " + adminConf + " --cache-dir /dev/null --request-timeout 10s"

	// Where the Pod network's CNI configs and plugins go, as the runtimes and the kubelet look for them
	cniConfigs = "/etc/cni/net.d"
	cniPlugins = "/opt/cni/bin"
)

// The kernel settings the kubelet changes as it starts, kube-proxy as it sets up its rules, and Cilium, which kubeadm
// reset leaves as they are (the kubelet's kernel tunables, kube-proxy's conntrack and route_localnet, checked at
// v1.37.3, and those Cilium 1.20 changed on Debian 13)
var controlPlaneSettings = []string{
	"kernel.keys.root_maxbytes", "kernel.keys.root_maxkeys", "kernel.panic", "kernel.panic_on_oops", "vm.overcommit_memory", "vm.panic_on_oom",
	"net.ipv4.conf.all.route_localnet", "net.netfilter.nf_conntrack_max", "net.netfilter.nf_conntrack_tcp_timeout_close_wait",
	"net.netfilter.nf_conntrack_tcp_timeout_established", "kernel.timer_migration", "kernel.unprivileged_bpf_disabled",
	"net.ipv4.fib_multipath_use_neigh", "net.ipv4.conf.all.rp_filter", "net.core.bpf_jit_enable",
}

// The directories kubeadm init and the kubelet make, which kubeadm reset empties or leaves, and what the Pod network
// keeps its state in: the CNI plugins' state, Flannel's subnet lease, the Pods' network namespaces, and Cilium's sysctl
// override, its state, with the cgroup2 mount it makes there, and its BPF pins; and the BPF pins of crun, CRI-O's
// runtime, made as it runs the first container
var controlPlanePaths = []string{"/etc/kubernetes/pki", "/etc/kubernetes/tmp", "/var/lib/etcd", "/var/log/pods", "/var/log/containers",
	"/usr/libexec/kubernetes", "/var/lib/cni", "/run/flannel", "/run/netns", "/etc/sysctl.d/99-zzz-override_cilium.conf", "/run/cilium",
	"/sys/fs/bpf/cilium", "/sys/fs/bpf/tc", "/sys/fs/bpf/crun"}

// The control plane's components, which kubeadm runs as static Pods
var controlPlaneComponents = []string{"etcd", "kube-apiserver", "kube-controller-manager", "kube-scheduler"}

// How long the control plane's components have to turn ready once kubeadm init is over, and how often Velrod asks;
// tests shorten them
var (
	readyTimeout = 3 * time.Minute
	pollInterval = 3 * time.Second
)

// createControlPlane creates the cluster on its control plane with kubeadm init, from a config Velrod writes, and waits
// for the control plane's components to be ready. It returns what it changed, including on failure.
func createControlPlane(ctx context.Context, conn *node, c clusters.Cluster, n nodes.Node, runID uuid.UUID) ([]Change, error) {
	s := &stageChanges{node: conn, suffix: ".velrod-" + runID.String()[:8]}
	err := s.createControlPlane(ctx, c, n)
	return s.changes, err
}

func (s *stageChanges) createControlPlane(ctx context.Context, c clusters.Cluster, n nodes.Node) error {
	socket := criSocket(c)
	// The checks found no Kubernetes before setup, so what kubeadm left is from an earlier try of this stage, whose record undoes it
	if left, err := s.existing(ctx, []string{adminConf, "/etc/kubernetes/manifests/kube-apiserver.yaml"}); err != nil {
		return err
	} else if len(left) > 0 {
		s.log(runlog.Info, "kubeadm init ran here on an earlier try that didn't finish, so Velrod resets the node and runs it again.")
		if err := s.change(ctx, "kubeadm reset --force --cri-socket "+socket+" --cleanup-tmp-dir", ""); err != nil {
			return err
		}
	}

	// The version the Packages stage installed, rather than the latest kubeadm would look up
	version, err := s.kubeadmVersion(ctx)
	if err != nil {
		return err
	}
	config := kubeadmConfig(c, n, socket, version)

	// Recorded first, so whatever kubeadm gets through is undone
	change, err := s.baseline(ctx, ChangeControlPlane, socket, version)
	if err != nil {
		return err
	}
	s.changes = append(s.changes, change)
	recorded := len(s.changes) - 1

	s.log(runlog.Info, fmt.Sprintf("Creating the cluster with kubeadm init, at Kubernetes %s, from this config:", version))
	for line := range strings.SplitSeq(strings.TrimRight(config, "\n"), "\n") {
		s.log(runlog.Info, "  "+line)
	}
	s.log(runlog.Info, "Pulling the control plane's images first, which can take a few minutes.")
	if err := s.change(ctx, "kubeadm config images pull --config /dev/stdin", config); err != nil {
		return err
	}
	// The bootstrap token it would print lets anyone holding it join a node, so it stays out of the log
	if err := s.change(ctx, "kubeadm init --config /dev/stdin --skip-token-print", config); err != nil {
		return err
	}
	s.changes[recorded].Partial = false
	if err := s.waitForControlPlane(ctx, n.Name); err != nil {
		return err
	}
	if err := s.deleteJoinTokens(ctx); err != nil {
		return err
	}
	if err := s.giveObserver(ctx); err != nil {
		return err
	}
	if !c.KubectlForSSHUser {
		return nil
	}
	return s.giveKubeconfig(ctx, n.SSHUser)
}

// giveObserver gives Velrod's read-only account its access in the cluster, which Velrod reads the nodes' usage as.
func (s *stageChanges) giveObserver(ctx context.Context) error {
	s.log(runlog.Info, fmt.Sprintf("Giving Velrod's read-only account, %s, access to read the cluster's Nodes and their usage.", kube.Observer.Name))
	s.changes = append(s.changes, Change{Kind: ChangeObserver, Name: kube.Observer.Name})
	return s.change(ctx, kube.Apply, kube.Observer.Manifest)
}

// giveKubeconfig copies the cluster's admin kubeconfig to user's ~/.kube/config, as kubeadm's guide does, so it can run
// kubectl without sudo. One it had there is kept beside it, and one from an earlier try that's still the same stays.
func (s *stageChanges) giveKubeconfig(ctx context.Context, user string) error {
	out, ok, err := s.read(ctx, "getent passwd "+remote.Quote(user)+" | cut -d: -f6 && id -gn "+remote.Quote(user))
	if err != nil {
		return err
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if !ok || len(lines) != 2 || lines[0] == "" {
		return fmt.Errorf("couldn't find the home directory and group of %s, to give it a kubeconfig", user)
	}
	home, group := lines[0], lines[1]
	dir := path.Join(home, ".kube")
	change := Change{Kind: ChangeKubeconfig, Name: user, Path: path.Join(dir, "config")}

	existing, err := s.existing(ctx, []string{dir, change.Path})
	if err != nil {
		return err
	}
	if slices.Contains(existing, change.Path) {
		if _, same, err := s.read(ctx, "cmp -s "+adminConf+" "+remote.Quote(change.Path)); err != nil || same {
			return err
		}
		change.Backup = change.Path + s.suffix
		if err := s.change(ctx, "cp -p "+remote.Quote(change.Path)+" "+remote.Quote(change.Backup), ""); err != nil {
			return err
		}
	}
	owner := "-o " + remote.Quote(user) + " -g " + remote.Quote(group)
	cmd := "install -m 0600 " + owner + " " + adminConf + " " + remote.Quote(change.Path)
	if !slices.Contains(existing, dir) {
		change.Files = []string{dir}
		cmd = "install -d -m 0700 " + owner + " " + remote.Quote(dir) + " && " + cmd
	}
	s.log(runlog.Info, fmt.Sprintf("Giving %s a copy of the cluster's admin kubeconfig, as %s, so it can run kubectl.", user, change.Path))
	if change.Backup != "" {
		s.log(runlog.Info, fmt.Sprintf("The kubeconfig %s had there is kept as %s, and comes back when the setup is rolled back.", user, change.Backup))
	}
	err = s.change(ctx, cmd, "")
	// Made in part, it counts as made, for undoing
	s.changes = append(s.changes, change)
	return err
}

// deleteJoinTokens deletes the join token kubeadm init makes, which would let anyone holding it join a node for a day:
// Velrod makes one for the workers when they join, and deletes that too.
func (s *stageChanges) deleteJoinTokens(ctx context.Context) error {
	out, ok, err := s.read(ctx, `kubeadm token list -o jsonpath='{.token}{"\n"}'`)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("couldn't list the cluster's join tokens")
	}
	// A token is its ID, then its secret; the ID alone deletes it, and keeps the secret out of the log
	var ids []string
	for token := range strings.FieldsSeq(out) {
		id, _, _ := strings.Cut(token, ".")
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil
	}
	s.log(runlog.Info, "Deleting the join token kubeadm init made: Velrod makes one for the workers when they join.")
	return s.change(ctx, "kubeadm token delete "+strings.Join(ids, " "), "")
}

// kubeadmVersion is the version of the kubeadm on the node, like v1.37.3.
func (n *node) kubeadmVersion(ctx context.Context) (string, error) {
	out, _, err := n.read(ctx, "kubeadm version -o short")
	if err != nil {
		return "", err
	}
	if version := versionIn(out); version != "nothing" {
		return version, nil
	}
	return "", fmt.Errorf("kubeadm didn't say its version: %q", strings.TrimSpace(out))
}

// baseline is the change kubeadm init or join is about to make, at version, on the runtime at socket. It records what
// kubeadm reset leaves on the node, as it is before kubeadm runs, which undoing the change puts back: the kernel
// settings, images, virtual links, CNI files and routing rules, and which of the paths the cluster makes aren't there.
func (s *stageChanges) baseline(ctx context.Context, kind ChangeKind, socket, version string) (Change, error) {
	change := Change{Kind: kind, Path: socket, Value: version, Partial: true}
	var err error
	if change.Settings, err = s.settings(ctx); err != nil {
		return Change{}, err
	}
	if change.Images, err = s.images(ctx, socket); err != nil {
		return Change{}, err
	}
	if change.Links, err = s.virtualLinks(ctx); err != nil {
		return Change{}, err
	}
	if change.CNI, err = s.cniFiles(ctx); err != nil {
		return Change{}, err
	}
	if change.Rules, err = s.routingRules(ctx); err != nil {
		return Change{}, err
	}
	existing, err := s.existing(ctx, controlPlanePaths)
	if err != nil {
		return Change{}, err
	}
	for _, p := range controlPlanePaths {
		if !slices.Contains(existing, p) {
			change.Files = append(change.Files, p)
		}
	}
	return change, nil
}

func criSocket(c clusters.Cluster) string {
	if c.ContainerRuntime == clusters.RuntimeCRIO {
		return crioSocket
	}
	return containerdSocket
}

// kubeadmConfig is kubeadm init's config for the cluster, in kubeadm's v1beta4 API
// (kubernetes.io/docs/reference/config-api/kubeadm-config.v1beta4, checked 2026-12-05). Its strings are quoted, so a
// cluster named like a number or a boolean stays a name.
func kubeadmConfig(c clusters.Cluster, n nodes.Node, socket, version string) string {
	var b strings.Builder
	b.WriteString("apiVersion: kubeadm.k8s.io/v1beta4\nkind: InitConfiguration\nnodeRegistration:\n")
	fmt.Fprintf(&b, "  name: %q\n  criSocket: %q\n", n.Name, socket)
	if c.ScheduleOnControlPlane {
		// Without kubeadm's taint, workloads run on the control plane too
		b.WriteString("  taints: []\n")
	}
	if n.InternalIP.IsValid() {
		// Otherwise kubeadm and the kubelet take the address of the default route, as the checks found
		fmt.Fprintf(&b, "  kubeletExtraArgs:\n    - name: node-ip\n      value: %q\nlocalAPIEndpoint:\n  advertiseAddress: %q\n", n.InternalIP, n.InternalIP)
	}
	b.WriteString("---\napiVersion: kubeadm.k8s.io/v1beta4\nkind: ClusterConfiguration\n")
	fmt.Fprintf(&b, "clusterName: %q\nkubernetesVersion: %q\n", c.Name, version)
	if c.ControlPlaneEndpoint != "" {
		fmt.Fprintf(&b, "controlPlaneEndpoint: %q\n", c.ControlPlaneEndpoint)
	}
	fmt.Fprintf(&b, "networking:\n  podSubnet: %q\n  serviceSubnet: %q\n  dnsDomain: %q\n", c.PodNetworkCIDR, c.ServiceCIDR, c.DNSDomain)
	// The API server's certificate also names the address Velrod reaches the node at, so Velrod can reach it there
	fmt.Fprintf(&b, "apiServer:\n  certSANs:\n    - %q\n", n.Address)
	return b.String()
}

// settings reads those of controlPlaneSettings the kernel has.
func (n *node) settings(ctx context.Context) (map[string]string, error) {
	out, _, err := n.read(ctx, "sysctl -e "+strings.Join(controlPlaneSettings, " "))
	if err != nil {
		return nil, err
	}
	settings := map[string]string{}
	for line := range strings.SplitSeq(out, "\n") {
		if key, value, ok := strings.Cut(line, " = "); ok && slices.Contains(controlPlaneSettings, key) {
			settings[key] = value
		}
	}
	return settings, nil
}

// virtualLinks lists the node's virtual network links, such as bridges, VXLAN links and veths, which a Pod network adds.
func (n *node) virtualLinks(ctx context.Context) ([]string, error) {
	out, ok, err := n.read(ctx, "ls /sys/devices/virtual/net")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("couldn't list the server's virtual network links")
	}
	return strings.Fields(out), nil
}

// cniFiles lists what's in the CNI config and plugin directories, where a Pod network adds its own.
func (n *node) cniFiles(ctx context.Context) ([]string, error) {
	out, _, err := n.read(ctx, "find "+cniConfigs+" "+cniPlugins+" -mindepth 1 -maxdepth 1 2>/dev/null")
	if err != nil {
		return nil, err
	}
	// Recorded even when there are none, so undoing knows it was looked at
	return append([]string{}, strings.Fields(out)...), nil
}

// routingRules lists the node's routing rules, IPv4's then IPv6's, each after its family's flag.
func (n *node) routingRules(ctx context.Context) ([]string, error) {
	var rules []string
	for _, family := range []string{"-4", "-6"} {
		out, ok, err := n.read(ctx, "ip "+family+" rule")
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("couldn't list the server's %s routing rules", map[string]string{"-4": "IPv4", "-6": "IPv6"}[family])
		}
		for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
			if line != "" {
				rules = append(rules, family+" "+line)
			}
		}
	}
	return rules, nil
}

// crictl talks to the runtime at socket, with no config file to look for. Each call gets a minute rather than its 2 s
// default, which removing the images of a control plane upgraded once, with CRI-O, takes longer than.
func crictl(socket string) string {
	return "crictl --config /dev/null --runtime-endpoint " + socket + " --timeout 60s"
}

// runningContainers lists the IDs of the containers of the control plane's components that run, one a line, and
// allContainers those that stopped too. Only its own count, as an app may run an etcd as well.
func runningContainers(socket string, components []string) string {
	return crictl(socket) + " ps -q" + ofControlPlane(components)
}

func allContainers(socket string, components []string) string {
	return crictl(socket) + " ps -a -q" + ofControlPlane(components)
}

func ofControlPlane(components []string) string {
	return " --label io.kubernetes.pod.namespace=kube-system --name '^(" + strings.Join(components, "|") + ")$'"
}

// images lists the IDs of the images the runtime at socket holds.
func (n *node) images(ctx context.Context, socket string) ([]string, error) {
	return n.ids(ctx, "the images", crictl(socket)+" images -q")
}

// ids are those the crictl command cmd lists, of what it names.
func (n *node) ids(ctx context.Context, what, cmd string) ([]string, error) {
	out, ok, err := n.read(ctx, cmd)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("crictl couldn't list %s: %s", what, cmd)
	}
	return strings.Fields(out), nil
}

// waitForControlPlane waits for each of the control plane's components to run ready on the node, as the API server
// reports them.
func (s *stageChanges) waitForControlPlane(ctx context.Context, name string) error {
	s.log(runlog.Info, "Waiting for the control plane's components to be ready.")
	if err := waitFor(ctx, readyTimeout, func() (string, error) { return s.notReady(ctx, name, controlPlaneComponents, nil) }); err != nil {
		return fmt.Errorf("the control plane wasn't ready in time after kubeadm init: %w; crictl ps -a on the node lists its containers", err)
	}
	s.log(runlog.Info, "The control plane is ready: etcd, the API server, the controller manager and the scheduler.")
	s.log(runlog.Info, fmt.Sprintf("%s shows as NotReady, and CoreDNS waits, until a Pod network is installed.", name))
	return nil
}

// waitFor asks check until it says nothing's left to wait for, or until timeout, when it returns what check said last.
func waitFor(ctx context.Context, timeout time.Duration, check func() (string, error)) error {
	deadline := time.Now().Add(timeout)
	for {
		waiting, err := check()
		if err != nil || waiting == "" {
			return err
		}
		if time.Now().After(deadline) {
			return errors.New(waiting)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

// notReady says which of the control plane's components aren't running ready on the node yet, or nothing once they all are.
// One in a container of before's, by its ID, doesn't count: the API server says it's ready for a while after it's gone.
func (s *stageChanges) notReady(ctx context.Context, name string, components, before []string) (string, error) {
	out, ok, err := s.read(ctx, kubectl+" get --raw "+remote.Quote("/api/v1/namespaces/kube-system/pods?labelSelector=tier%3Dcontrol-plane"))
	if err != nil {
		return "", err
	}
	if !ok {
		return "the API server doesn't answer", nil
	}
	var pods struct {
		Items []struct {
			Metadata struct {
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
			Spec struct {
				NodeName string `json:"nodeName"`
			} `json:"spec"`
			Status struct {
				Conditions []struct {
					Type   string `json:"type"`
					Status string `json:"status"`
				} `json:"conditions"`
				ContainerStatuses []struct {
					// As containerd://<ID>
					ContainerID string `json:"containerID"`
				} `json:"containerStatuses"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &pods); err != nil {
		return "", fmt.Errorf("couldn't read the control plane's Pods from the API server: %w", err)
	}
	ready := map[string]bool{}
	for _, p := range pods.Items {
		old := false
		for _, c := range p.Status.ContainerStatuses {
			_, id, _ := strings.Cut(c.ContainerID, "://")
			old = old || slices.Contains(before, id)
		}
		if old {
			continue
		}
		for _, c := range p.Status.Conditions {
			if p.Spec.NodeName == name && c.Type == "Ready" && c.Status == "True" {
				ready[p.Metadata.Labels["component"]] = true
			}
		}
	}
	var waiting []string
	for _, component := range components {
		if !ready[component] {
			waiting = append(waiting, component)
		}
	}
	switch len(waiting) {
	case 0:
		return "", nil
	case 1:
		return waiting[0] + " isn't ready", nil
	}
	return prose.JoinAnd(waiting) + " aren't ready", nil
}
