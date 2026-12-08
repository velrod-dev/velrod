package connect

import (
	"cmp"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

// Found is a cluster as its control plane describes it, and why Velrod can't take it in, if it can't.
type Found struct {
	// Name is kubeadm's name for the cluster
	Name string
	// Release is the API server's, as v1.37.3, and KubernetesVersion its minor version, as 1.37
	Release, KubernetesVersion string
	ContainerRuntime           clusters.Runtime
	CNI                        clusters.CNI
	// PodNetworkCIDR is the network Pods get their IPs from, which with Cilium can be its own rather than kubeadm's
	PodNetworkCIDR, ServiceCIDR, DNSDomain string
	// ControlPlaneEndpoint is kubeadm's, empty when the cluster has none
	ControlPlaneEndpoint   string
	ScheduleOnControlPlane bool
	// Nodes lists the control plane first, then the workers by name
	Nodes []FoundNode
	// Problems say what keeps Velrod from taking the cluster in; there are none when it can
	Problems []string
}

// FoundNode is one of the cluster's Nodes.
type FoundNode struct {
	Name string
	Role nodes.Role
	// InternalIP is its IPv4 InternalIP, empty without one
	InternalIP string
	// Identity is the server that runs it, as its kubelet reports it
	Identity nodes.Identity
	Ready    bool
}

// cluster is what read.sh read of a cluster on its control plane.
type cluster struct {
	// login is the server Velrod logged in to
	login nodes.Identity
	// apt is whether that server has apt-get
	apt bool
	// release is the API server's, as v1.37.3
	release string
	// config is kubeadm's, nil when the cluster has none
	config *clusterConfiguration
	nodes  []kubeNode
	// daemonSets are the names of the DaemonSets the cluster runs
	daemonSets []string
	// cilium is Cilium's config, nil when Cilium doesn't run
	cilium map[string]string
}

// clusterConfiguration is what Velrod reads of kubeadm's ClusterConfiguration, which unset fields default as kubeadm
// does (kubernetes.io/docs/reference/config-api/kubeadm-config.v1beta4, checked 2026-12-07).
type clusterConfiguration struct {
	ClusterName          string `json:"clusterName"`
	ControlPlaneEndpoint string `json:"controlPlaneEndpoint"`
	Networking           struct {
		PodSubnet     string `json:"podSubnet"`
		ServiceSubnet string `json:"serviceSubnet"`
		DNSDomain     string `json:"dnsDomain"`
	} `json:"networking"`
}

// kubeNode is what Velrod reads of a Node.
type kubeNode struct {
	Metadata struct {
		Name   string            `json:"name"`
		Labels map[string]string `json:"labels"`
	} `json:"metadata"`
	Spec struct {
		Taints []taint `json:"taints"`
	} `json:"spec"`
	Status struct {
		Addresses []struct {
			Type    string `json:"type"`
			Address string `json:"address"`
		} `json:"addresses"`
		Conditions []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
		} `json:"conditions"`
		NodeInfo struct {
			MachineID               string `json:"machineID"`
			SystemUUID              string `json:"systemUUID"`
			ContainerRuntimeVersion string `json:"containerRuntimeVersion"`
		} `json:"nodeInfo"`
	} `json:"status"`
}

// taint is what Velrod reads of a Node's taint.
type taint struct {
	Key    string `json:"key"`
	Effect string `json:"effect"`
}

// The label and taint kubeadm gives a control plane
const controlPlaneRole = "node-role.kubernetes.io/control-plane"

// problems collects what keeps Velrod from taking a cluster in, each a sentence.
type problems []string

func (p *problems) add(format string, args ...any) { *p = append(*p, fmt.Sprintf(format, args...)) }

// found is the cluster as Velrod would take it in, with every reason it can't, in the order Velrod checks them.
func (c cluster) found() Found {
	var p problems
	f := Found{Release: c.release, KubernetesVersion: minor(c.release)}
	if c.config == nil {
		p.add("The cluster has no kubeadm-config ConfigMap, so kubeadm didn't make it, and Velrod connects clusters kubeadm made.")
		c.config = &clusterConfiguration{}
	}
	f.Nodes, f.ScheduleOnControlPlane = c.foundNodes(&p)
	if !slices.Contains(clusters.KubernetesVersions, f.KubernetesVersion) {
		p.add("The cluster runs Kubernetes %s, and Velrod manages %s.", strings.TrimPrefix(c.release, "v"), prose.JoinAnd(clusters.KubernetesVersions))
	}
	f.ContainerRuntime = c.runtime(&p)
	f.CNI = c.cni(&p)

	f.Name = cmp.Or(c.config.ClusterName, "kubernetes")
	f.ControlPlaneEndpoint = c.config.ControlPlaneEndpoint
	f.PodNetworkCIDR = c.podNetwork(f.CNI, &p)
	f.ServiceCIDR = cmp.Or(c.config.Networking.ServiceSubnet, "10.96.0.0/12")
	f.DNSDomain = cmp.Or(c.config.Networking.DNSDomain, "cluster.local")
	ipv4Network(&p, "Pod network", f.PodNetworkCIDR)
	ipv4Network(&p, "Service network", f.ServiceCIDR)

	if !c.apt {
		p.add("The control plane has no apt-get, and Velrod manages servers that install packages with apt, such as Debian and Ubuntu.")
	}
	f.Problems = p
	return f
}

// foundNodes lists the cluster's Nodes, the control plane first, and says whether workloads may run on it. A cluster
// needs one control plane, which must be the server Velrod logged in to, and Nodes named as Velrod names nodes.
func (c cluster) foundNodes(p *problems) ([]FoundNode, bool) {
	var controlPlanes, workers []FoundNode
	var misnamed []string
	schedule := false
	for _, n := range c.nodes {
		fn := FoundNode{Name: n.Metadata.Name, Role: nodes.RoleWorker, InternalIP: n.internalIP(), Identity: nodes.Identity{
			MachineID: n.Status.NodeInfo.MachineID, SystemUUID: n.Status.NodeInfo.SystemUUID}, Ready: n.ready()}
		// Kubernetes allows a Node's name dots, as in a host name, and up to 253 characters
		if !validation.IsDNSLabel(fn.Name) {
			misnamed = append(misnamed, fn.Name)
		}
		if _, ok := n.Metadata.Labels[controlPlaneRole]; !ok {
			workers = append(workers, fn)
			continue
		}
		fn.Role = nodes.RoleControlPlane
		controlPlanes = append(controlPlanes, fn)
		schedule = !slices.Contains(n.Spec.Taints, taint{Key: controlPlaneRole, Effect: "NoSchedule"})
	}
	byName := func(a, b FoundNode) int { return strings.Compare(a.Name, b.Name) }
	slices.SortFunc(controlPlanes, byName)
	slices.SortFunc(workers, byName)

	switch len(controlPlanes) {
	case 0:
		p.add("No Node in the cluster has the control plane's role, %s.", controlPlaneRole)
	case 1:
		if !controlPlanes[0].Identity.Same(c.login) {
			p.add("Velrod logged in to a server other than the cluster's control plane, %s, going by the machine ID and system UUID its Node reports.", controlPlanes[0].Name)
		}
	default:
		names := make([]string, len(controlPlanes))
		for i, n := range controlPlanes {
			names[i] = n.Name
		}
		p.add("The cluster has %d control planes, %s, and Velrod manages clusters with one for now.", len(controlPlanes), prose.JoinAnd(names))
	}
	if len(misnamed) > 0 {
		subject := "The Node " + misnamed[0] + " has a name"
		if len(misnamed) > 1 {
			subject = "The Nodes " + prose.JoinAnd(misnamed) + " have names"
		}
		p.add("%s with dots, or longer than 63 characters, and Velrod names nodes with up to 63 lowercase letters, digits and hyphens.", subject)
	}
	return append(controlPlanes, workers...), schedule
}

// runtime is the container runtime every node runs, as the kubelets report it, as containerd://2.4.3.
func (c cluster) runtime(p *problems) clusters.Runtime {
	known := map[string]clusters.Runtime{"containerd": clusters.RuntimeContainerd, "cri-o": clusters.RuntimeCRIO}
	byRuntime := map[string][]string{}
	for _, n := range c.nodes {
		name, _, _ := strings.Cut(n.Status.NodeInfo.ContainerRuntimeVersion, "://")
		byRuntime[name] = append(byRuntime[name], n.Metadata.Name)
	}
	var runtimes []clusters.Runtime
	for _, name := range slices.Sorted(maps.Keys(byRuntime)) {
		r, ok := known[name]
		if !ok {
			p.add("%s %s, and Velrod manages containerd and CRI-O.", prose.JoinAnd(byRuntime[name]), runs(len(byRuntime[name]), cmp.Or(name, "an unknown container runtime")))
			continue
		}
		runtimes = append(runtimes, r)
	}
	if len(runtimes) > 1 {
		p.add("The nodes run both containerd and CRI-O, and Velrod runs one container runtime on every node.")
	}
	if len(runtimes) == 1 {
		return runtimes[0]
	}
	return ""
}

// runs is "runs x" for one node, "run x" for several
func runs(n int, what string) string {
	if n == 1 {
		return "runs " + what
	}
	return "run " + what
}

// cni is the Pod network add-on the cluster runs, by the name of its DaemonSet, as Flannel's manifest and Cilium's
// chart name them (Cilium's v1.20.5 chart, checked 2026-12-08).
func (c cluster) cni(p *problems) clusters.CNI {
	flannel, cilium := slices.Contains(c.daemonSets, "kube-flannel-ds"), slices.Contains(c.daemonSets, "cilium")
	switch {
	case flannel && cilium:
		p.add("The cluster runs both Flannel and Cilium, and Velrod manages clusters with one Pod network add-on.")
	case flannel:
		return clusters.CNIFlannel
	case cilium:
		return clusters.CNICilium
	default:
		p.add("The cluster runs neither Flannel nor Cilium, the Pod network add-ons Velrod manages for now.")
	}
	return ""
}

// podNetwork is the network Pods get their IPs from: kubeadm's, which the nodes' Pod networks are cut from, unless
// Cilium gives the IPs out of its own pool, as its default cluster-pool IPAM mode does (docs.cilium.io/en/stable/
// network/concepts/ipam, and the cilium-config of its v1.20.5 chart, checked 2026-12-08).
func (c cluster) podNetwork(cni clusters.CNI, p *problems) string {
	kubeadm := c.config.Networking.PodSubnet
	if cni != clusters.CNICilium {
		return kubeadm
	}
	switch mode := cmp.Or(c.cilium["ipam"], "cluster-pool"); mode {
	case "kubernetes":
		return kubeadm
	case "cluster-pool":
		pool := strings.Fields(c.cilium["cluster-pool-ipv4-cidr"])
		if len(pool) > 1 {
			p.add("Cilium gives Pods IPs from several networks, %s, and Velrod manages clusters with one Pod network.", prose.JoinAnd(pool))
			return ""
		}
		return strings.Join(pool, "")
	default:
		p.add("Cilium gives Pods IPs in its %s IPAM mode, and Velrod manages its cluster-pool and kubernetes modes.", mode)
		return ""
	}
}

// ipv4Network adds a problem unless network is one IPv4 network, as Velrod's clusters have.
func ipv4Network(p *problems, what, network string) {
	prefix, err := netip.ParsePrefix(network)
	switch {
	case network == "":
		p.add("Velrod couldn't find the cluster's %s.", what)
	case strings.Contains(network, ","):
		p.add("The cluster's %s is dual-stack, %s, and Velrod manages IPv4 clusters for now.", what, network)
	case err != nil || !prefix.Addr().Is4():
		p.add("The cluster's %s, %s, isn't an IPv4 network, and Velrod manages IPv4 clusters for now.", what, network)
	}
}

// internalIP is the Node's IPv4 InternalIP, or empty.
func (n kubeNode) internalIP() string {
	for _, a := range n.Status.Addresses {
		if ip, err := netip.ParseAddr(a.Address); a.Type == "InternalIP" && err == nil && ip.Is4() {
			return ip.String()
		}
	}
	return ""
}

func (n kubeNode) ready() bool {
	for _, cond := range n.Status.Conditions {
		if cond.Type == "Ready" {
			return cond.Status == "True"
		}
	}
	return false
}

// minor is a release's minor version, as 1.37 for v1.37.3.
func minor(release string) string {
	major, rest, _ := strings.Cut(strings.TrimPrefix(release, "v"), ".")
	minor, _, _ := strings.Cut(rest, ".")
	if major == "" || minor == "" {
		return ""
	}
	return major + "." + minor
}
