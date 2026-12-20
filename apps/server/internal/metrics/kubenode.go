package metrics

import (
	"net"
	"strconv"
	"strings"
	"time"
)

// kubeNode is the part of a Node Velrod reads, under the API server's names.
type kubeNode struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		Unschedulable bool `json:"unschedulable"`
	} `json:"spec"`
	Status struct {
		Capacity    map[string]string `json:"capacity"`
		Allocatable map[string]string `json:"allocatable"`
		Conditions  []struct {
			Type               string    `json:"type"`
			Status             string    `json:"status"`
			Reason             string    `json:"reason"`
			Message            string    `json:"message"`
			LastTransitionTime time.Time `json:"lastTransitionTime"`
		} `json:"conditions"`
		Addresses []struct {
			Type    string `json:"type"`
			Address string `json:"address"`
		} `json:"addresses"`
		DaemonEndpoints struct {
			KubeletEndpoint struct {
				Port int `json:"Port"`
			} `json:"kubeletEndpoint"`
		} `json:"daemonEndpoints"`
		// RuntimeHandlers say what each of the runtime's handlers supports; the one named "" is the default
		RuntimeHandlers []struct {
			Name     string `json:"name"`
			Features struct {
				UserNamespaces bool `json:"userNamespaces"`
			} `json:"features"`
		} `json:"runtimeHandlers"`
		NodeInfo struct {
			KubeletVersion          string `json:"kubeletVersion"`
			KernelVersion           string `json:"kernelVersion"`
			OSImage                 string `json:"osImage"`
			ContainerRuntimeVersion string `json:"containerRuntimeVersion"`
			Architecture            string `json:"architecture"`
		} `json:"nodeInfo"`
	} `json:"status"`
}

// The kubelet's port when its Node doesn't say, as kubeadm leaves it
const defaultKubeletPort = 10250

// kubeletAddress is where the node's kubelet listens, as its Node says: its internal IP, which the kubelet binds when
// it doesn't bind every address, or its loopback when the Node lists none.
func (k kubeNode) kubeletAddress() string {
	host := "127.0.0.1"
	for _, a := range k.Status.Addresses {
		if a.Type == "InternalIP" && net.ParseIP(a.Address).To4() != nil {
			host = a.Address
			break
		}
	}
	port := k.Status.DaemonEndpoints.KubeletEndpoint.Port
	if port == 0 {
		port = defaultKubeletPort
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

// kubernetes is what Velrod keeps of the Node.
func (k kubeNode) kubernetes() *KubernetesNode {
	info := k.Status.NodeInfo
	n := &KubernetesNode{
		Capacity:         resources(k.Status.Capacity),
		Allocatable:      resources(k.Status.Allocatable),
		Unschedulable:    k.Spec.Unschedulable,
		KubeletVersion:   info.KubeletVersion,
		KernelVersion:    info.KernelVersion,
		OSImage:          info.OSImage,
		ContainerRuntime: info.ContainerRuntimeVersion,
		Architecture:     info.Architecture,
		UserNamespaces:   k.userNamespaces(),
		Conditions:       make([]Condition, len(k.Status.Conditions)),
	}
	for i, c := range k.Status.Conditions {
		n.Conditions[i] = Condition{Type: c.Type, Status: c.Status, Reason: c.Reason, Message: c.Message, Since: c.LastTransitionTime}
	}
	return n
}

// resources reads a Node's capacity or allocatable resources, leaving out any it doesn't list or that don't read.
func resources(list map[string]string) Resources {
	quantity := func(name string) float64 {
		v, _ := parseQuantity(list[name])
		return v
	}
	return Resources{
		CPUCores:         quantity("cpu"),
		Memory:           int64(quantity("memory")),
		EphemeralStorage: int64(quantity("ephemeral-storage")),
		Pods:             int64(quantity("pods")),
	}
}

// userNamespaces reports whether the node can run Pods in user namespaces of their own: its runtime's default handler
// supports them, as the kubelet reports, on Linux 6.3 or later, the first to idmap the tmpfs mounts Secrets come in
// (kubernetes.io/docs/concepts/workloads/pods/user-namespaces, checked 2026-12-20).
func (k kubeNode) userNamespaces() bool {
	supported := false
	for _, h := range k.Status.RuntimeHandlers {
		if h.Name == "" {
			supported = h.Features.UserNamespaces
		}
	}
	return supported && linuxAtLeast(k.Status.NodeInfo.KernelVersion, 6, 3)
}

// linuxAtLeast reports whether a kernel's release, such as 6.12.118+deb13-cloud-amd64, is major.minor or later.
func linuxAtLeast(release string, major, minor int) bool {
	parts := strings.SplitN(release, ".", 3)
	if len(parts) < 2 {
		return false
	}
	gotMajor, err1 := strconv.Atoi(parts[0])
	digits := parts[1]
	if end := strings.IndexFunc(digits, func(r rune) bool { return r < '0' || r > '9' }); end >= 0 {
		digits = digits[:end]
	}
	gotMinor, err2 := strconv.Atoi(digits)
	if err1 != nil || err2 != nil {
		return false
	}
	return gotMajor > major || gotMajor == major && gotMinor >= minor
}
