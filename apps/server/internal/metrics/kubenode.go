package metrics

import (
	"net"
	"strconv"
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
		Conditions:       make([]Condition, len(k.Status.Conditions)),
	}
	for i, c := range k.Status.Conditions {
		n.Conditions[i] = Condition{Type: c.Type, Status: c.Status, Reason: c.Reason, Message: c.Message, Since: c.LastTransitionTime}
	}
	return n
}

// ready reports whether the Node's Ready condition is True.
func (k kubeNode) ready() bool {
	for _, c := range k.Status.Conditions {
		if c.Type == "Ready" {
			return c.Status == "True"
		}
	}
	return false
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
