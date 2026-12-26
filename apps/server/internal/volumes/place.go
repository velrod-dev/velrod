package volumes

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/metrics"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
)

// Need is what a service asks of the node its volumes go on.
type Need struct {
	// CPU is in millicores, and Memory in MiB
	CPU, Memory int
	// Runs reports whether the service's image is built for nodes of the architecture
	Runs func(arch string) bool
}

// Spot is a node volumes could go on.
type Spot struct {
	Node nodes.Node
	// Problem says why they can't now, as the end of a sentence about the node, empty when they can
	Problem string
	// away says why nothing new can start there at all, whatever it needs, empty when something can
	away string
	// Free is how many bytes are free where its volumes' folders are, 0 while Velrod doesn't know
	Free int64
	// label is the Node's hostname label, which its volumes are bound to it by
	label string
}

// spots are the cluster's nodes, as somewhere for a service's volumes: from its Nodes and their Pods, and what Velrod last
// read of each node's filesystems.
func spots(cl clusters.Cluster, have []corev1.Node, pods []corev1.Pod, health map[uuid.UUID]metrics.Health, need Need) []Spot {
	asked := map[string]corev1.ResourceList{}
	for _, p := range pods {
		if p.Spec.NodeName == "" || p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		sum := asked[p.Spec.NodeName]
		if sum == nil {
			sum = corev1.ResourceList{}
			asked[p.Spec.NodeName] = sum
		}
		for _, c := range p.Spec.Containers {
			for _, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
				q := sum[name]
				q.Add(c.Resources.Requests[name])
				sum[name] = q
			}
		}
	}
	var out []Spot
	for _, n := range cl.Nodes {
		i := slices.IndexFunc(have, func(k corev1.Node) bool { return k.Name == n.Name })
		if i < 0 {
			continue
		}
		k := have[i]
		away := whyAway(k)
		out = append(out, Spot{Node: n, away: away, Problem: cmp.Or(away, whyNot(k, asked[k.Name], need)), Free: free(health[n.ID].Filesystems), label: k.Labels[corev1.LabelHostname]})
	}
	return out
}

// whyAway says why nothing new can start on the node now.
func whyAway(k corev1.Node) string {
	ready := slices.ContainsFunc(k.Status.Conditions, func(c corev1.NodeCondition) bool {
		return c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue
	})
	switch {
	case !ready:
		return "isn't Ready"
	case k.Spec.Unschedulable:
		return "is cordoned, so nothing new goes there"
	}
	return ""
}

// whyNot says why a service that needs so much can't go on the node, where asked is what its Pods asked for already.
func whyNot(k corev1.Node, asked corev1.ResourceList, need Need) string {
	left := func(name corev1.ResourceName) resource.Quantity {
		q := k.Status.Allocatable[name].DeepCopy()
		q.Sub(asked[name])
		return q
	}
	cpu, memory := left(corev1.ResourceCPU), left(corev1.ResourceMemory)
	switch {
	case slices.ContainsFunc(k.Spec.Taints, func(t corev1.Taint) bool {
		return t.Effect == corev1.TaintEffectNoSchedule || t.Effect == corev1.TaintEffectNoExecute
	}):
		return "takes no workloads"
	case need.Runs != nil && !need.Runs(k.Status.NodeInfo.Architecture):
		return fmt.Sprintf("is %s, which the image isn't built for", k.Status.NodeInfo.Architecture)
	case cpu.MilliValue() < int64(need.CPU):
		return fmt.Sprintf("has %d of the %d millicores it needs left", max(cpu.MilliValue(), 0), need.CPU)
	case memory.Value() < int64(need.Memory)<<20:
		return fmt.Sprintf("has %d of the %d MiB of memory it needs left", max(memory.Value(), 0)>>20, need.Memory)
	}
	return ""
}

// free is how many bytes are free on the filesystem that Folders is on: of those mounted at a folder it's in, the deepest.
func free(filesystems []metrics.Filesystem) int64 {
	var on *metrics.Filesystem
	for i, f := range filesystems {
		if at := strings.TrimSuffix(f.Path, "/") + "/"; strings.HasPrefix(Folders+"/", at) && (on == nil || len(f.Path) > len(on.Path)) {
			on = &filesystems[i]
		}
	}
	if on == nil {
		return 0
	}
	return max(on.Size-on.Used, 0)
}

// best is the spot volumes go on when nobody picked one: of those that can take them, the one with the most free.
func best(list []Spot) (Spot, bool) {
	can := slices.DeleteFunc(slices.Clone(list), func(s Spot) bool { return s.Problem != "" })
	if len(can) == 0 {
		return Spot{}, false
	}
	return slices.MaxFunc(can, func(a, b Spot) int {
		switch {
		case a.Free > b.Free:
			return 1
		case a.Free < b.Free:
			return -1
		}
		return 0
	}), true
}

// noSpot says why none of the spots can take a service's volumes.
func noSpot(list []Spot) error {
	why := make([]string, len(list))
	for i, s := range list {
		why[i] = s.Node.Name + " " + s.Problem
	}
	if len(why) == 0 {
		return &Error{"None of the cluster's Nodes are ones Velrod knows, so its volume can't go anywhere."}
	}
	return &Error{"No node can take its volume: " + prose.JoinAnd(why) + "."}
}
