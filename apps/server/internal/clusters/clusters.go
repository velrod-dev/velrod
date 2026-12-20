// Package clusters keeps track of the Kubernetes clusters Velrod creates with kubeadm: their
// settings and the nodes they are made of.
package clusters

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

// KubernetesVersions are the minor versions Velrod can install, newest first: the three the
// Kubernetes project maintains (kubernetes.io/releases, checked 2026-12-03). Each has its own apt
// repository on pkgs.k8s.io.
var KubernetesVersions = []string{"1.37", "1.36", "1.35"}

// Runtime is the container runtime every node of a cluster runs.
type Runtime string

const (
	RuntimeContainerd Runtime = "containerd"
	RuntimeCRIO       Runtime = "cri-o"
)

// CNI is the Pod network add-on a cluster runs.
type CNI string

const (
	CNIFlannel CNI = "flannel"
	CNICilium  CNI = "cilium"
)

// Name is the add-on's name, as its project writes it.
func (c CNI) Name() string {
	if c == CNICilium {
		return "Cilium"
	}
	return "Flannel"
}

// Cluster is a cluster's settings and its nodes.
type Cluster struct {
	ID                uuid.UUID
	Name              string
	KubernetesVersion string
	ContainerRuntime  Runtime
	CNI               CNI
	PodNetworkCIDR    netip.Prefix
	ServiceCIDR       netip.Prefix
	DNSDomain         string
	// ControlPlaneEndpoint is kubeadm's --control-plane-endpoint, or empty when unset
	ControlPlaneEndpoint   string
	ScheduleOnControlPlane bool
	// KubectlForSSHUser is whether setup gives the control plane's SSH user a copy of the admin kubeconfig, for kubectl
	KubectlForSSHUser bool
	CreatedAt         time.Time
	// Deleting is whether a rollback that deletes the cluster once it's done waits or runs
	Deleting bool
	// SetUp is whether the cluster's own setup is done, with no rollback of it since, or it's connected; workers added then
	// join on their own
	SetUp bool
	// Connected is whether Velrod connected the cluster, set up by someone else, rather than created it: the cluster
	// stays up whatever Velrod undoes, and Velrod sets up only the workers it adds
	Connected bool
	// Nodes lists control planes first, then workers, each in the order they were added
	Nodes []nodes.Node
	// Activity is the latest of Velrod's runs on the cluster or one of its nodes, nil before the first
	Activity *Activity
}

// Activity is one of Velrod's runs on a cluster or one of its nodes, of whichever kind: checks, a setup, an upgrade or a
// rollback.
type Activity struct {
	// Kind is checks, setup, upgrade or rollback, and Status queued, running, done or failed
	Kind   string `json:"kind"`
	Status string `json:"status"`
	// NodeID is the node it ran on alone, nil for a run of the whole cluster
	NodeID *uuid.UUID `json:"nodeId"`
	// Step is what a rollback undoes, and ThenDelete whether it deletes the cluster, or its node, once it's done
	Step       *string `json:"step"`
	ThenDelete bool    `json:"thenDelete"`
	// ChecksFailed is whether checks ran to the end with some of them failed
	ChecksFailed bool `json:"checksFailed"`
	// FromRelease and ToRelease are an upgrade's
	FromRelease *string    `json:"fromRelease"`
	ToRelease   *string    `json:"toRelease"`
	CreatedAt   time.Time  `json:"createdAt"`
	FinishedAt  *time.Time `json:"finishedAt"`
}

// New is a cluster as submitted, before it is checked and stored. Every field is required except
// ControlPlaneEndpoint; the API fills in its defaults first.
type New struct {
	Name                   string
	KubernetesVersion      string
	ContainerRuntime       Runtime
	CNI                    CNI
	PodNetworkCIDR         string
	ServiceCIDR            string
	DNSDomain              string
	ControlPlaneEndpoint   string
	ScheduleOnControlPlane bool
	KubectlForSSHUser      bool
	Nodes                  []nodes.New
}

// valid is a checked cluster, ready to store.
type valid struct {
	New
	podNetwork netip.Prefix
	services   netip.Prefix
}

// kubeadm puts no rule on the cluster name; it becomes the kubeconfig's cluster and the
// "kubernetes-admin@<name>" context, so it stays free of spaces and other shell-unfriendly characters
var clusterName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]{0,61}[A-Za-z0-9])?$`)

// Each node gets a /24 of the Pod network: kube-controller-manager's default for IPv4
const nodePodPrefix = 24

// normalize trims and checks every field, and every node, reporting all problems in one
// *validation.Error. Node fields are reported with their index, such as "nodes[1].address".
func (n New) normalize() (valid, error) {
	n.Name = strings.TrimSpace(n.Name)
	n.DNSDomain = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(n.DNSDomain)), ".")
	n.ControlPlaneEndpoint = strings.TrimSpace(n.ControlPlaneEndpoint)

	var errs validation.Errors
	if !clusterName.MatchString(n.Name) {
		errs.Add("name", "must be 1 to 63 letters, digits, hyphens, underscores or dots, starting and ending with a letter or digit")
	}
	if !slices.Contains(KubernetesVersions, n.KubernetesVersion) {
		errs.Add("kubernetesVersion", "must be one of "+strings.Join(KubernetesVersions, ", "))
	}
	if n.ContainerRuntime != RuntimeContainerd && n.ContainerRuntime != RuntimeCRIO {
		errs.Add("containerRuntime", "must be containerd or cri-o")
	}
	if n.CNI != CNIFlannel && n.CNI != CNICilium {
		errs.Add("cni", "must be flannel or cilium")
	}
	podNetwork, podOK := parseNetwork(&errs, "podNetworkCidr", n.PodNetworkCIDR)
	services, servicesOK := parseNetwork(&errs, "serviceCidr", n.ServiceCIDR)
	if podOK {
		n.PodNetworkCIDR = podNetwork.String()
		if podNetwork.Bits() > nodePodPrefix {
			errs.Add("podNetworkCidr", "must be /24 or larger, since each node gets a /24 of it")
		} else if capacity := 1 << (nodePodPrefix - podNetwork.Bits()); len(n.Nodes) > capacity {
			errs.Add("podNetworkCidr", fmt.Sprintf("has room for %d nodes, since each node gets a /24 of it", capacity))
		}
	}
	if servicesOK {
		n.ServiceCIDR = services.String()
		if podOK && podNetwork.Overlaps(services) {
			errs.Add("serviceCidr", "must not overlap the Pod network")
		}
	}
	if !validation.IsDNSName(n.DNSDomain) {
		errs.Add("dnsDomain", "must be a DNS domain, such as cluster.local")
	}
	if n.ControlPlaneEndpoint != "" {
		if endpoint, ok := canonicalEndpoint(n.ControlPlaneEndpoint); ok {
			n.ControlPlaneEndpoint = endpoint
		} else {
			errs.Add("controlPlaneEndpoint", "must be a host name or an IP address, with an optional port, such as k8s.example.com:6443")
		}
	}

	n.Nodes = checkNodes(&errs, n.Nodes)
	// A node whose cluster IP falls inside the Pod or Service network would have its traffic routed away
	for i, node := range n.Nodes {
		for _, field := range []struct{ name, value string }{{"address", node.Address}, {"internalIp", node.InternalIP}} {
			ip, err := netip.ParseAddr(field.value)
			if err != nil {
				continue
			}
			if podOK && podNetwork.Contains(ip) {
				errs.Add(fmt.Sprintf("nodes[%d].%s", i, field.name), "is inside the Pod network")
			}
			if servicesOK && services.Contains(ip) {
				errs.Add(fmt.Sprintf("nodes[%d].%s", i, field.name), "is inside the Service network")
			}
		}
	}

	if err := errs.Err(); err != nil {
		return valid{}, err
	}
	return valid{New: n, podNetwork: podNetwork, services: services}, nil
}

// parseNetwork parses an IPv4 CIDR whose host bits are zero, reporting problems under field.
func parseNetwork(errs *validation.Errors, field, s string) (netip.Prefix, bool) {
	p, err := netip.ParsePrefix(strings.TrimSpace(s))
	switch {
	case err != nil:
		errs.Add(field, "must be a network in CIDR notation, such as 10.244.0.0/16")
	case !p.Addr().Is4():
		errs.Add(field, "must be an IPv4 network; IPv6 and dual-stack clusters come later")
	case p != p.Masked():
		errs.Add(field, "must start at its network address: did you mean "+p.Masked().String()+"?")
	default:
		return p, true
	}
	return netip.Prefix{}, false
}

// CheckNodes normalizes each node and checks the cluster's shape, as Create does, so the nodes of a cluster to connect
// are checked before Velrod logs in to them. It reports every problem in one *validation.Error, with each node's fields
// under its index, such as "nodes[1].address".
func CheckNodes(list []nodes.New) ([]nodes.New, error) {
	var errs validation.Errors
	list = checkNodes(&errs, list)
	return list, errs.Err()
}

// checkNodes normalizes each node and checks the cluster's shape: exactly one control plane for
// now, and no name or SSH endpoint used twice.
func checkNodes(errs *validation.Errors, list []nodes.New) []nodes.New {
	controlPlanes := 0
	for _, node := range list {
		if node.Role == nodes.RoleControlPlane {
			controlPlanes++
		}
	}
	switch {
	case controlPlanes == 0:
		errs.Add("nodes", "must include a control plane node")
	case controlPlanes > 1:
		// Several control planes need a shared endpoint and certificate sharing (high availability)
		errs.Add("nodes", "can include only one control plane node for now")
	}

	names := make(map[string]bool, len(list))
	endpoints := make(map[string]bool, len(list))
	out := make([]nodes.New, len(list))
	for i, node := range list {
		prefix := fmt.Sprintf("nodes[%d].", i)
		normalized, err := node.Normalize()
		if invalid, ok := errors.AsType[*validation.Error](err); ok {
			errs.AddAll(prefix, invalid)
			continue
		}
		if names[normalized.Name] {
			errs.Add(prefix+"name", "is already used by another node in this cluster")
		}
		endpoint := net.JoinHostPort(normalized.Address, strconv.Itoa(normalized.SSHPort))
		if endpoints[endpoint] {
			errs.Add(prefix+"address", "is already used by another node in this cluster on the same SSH port")
		}
		names[normalized.Name] = true
		endpoints[endpoint] = true
		out[i] = normalized
	}
	return out
}

// canonicalEndpoint accepts a host, or a host and port, and returns it in standard form.
func canonicalEndpoint(s string) (string, bool) {
	host, port := s, ""
	if h, p, err := net.SplitHostPort(s); err == nil {
		host, port = h, p
	}
	host, ok := validation.CanonicalHost(host)
	if !ok {
		return "", false
	}
	if port == "" {
		return host, true
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", false
	}
	return net.JoinHostPort(host, strconv.Itoa(n)), true
}
