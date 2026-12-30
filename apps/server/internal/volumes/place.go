package volumes

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	storagevolume "k8s.io/component-helpers/storage/volume"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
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
	// AVX is whether the service runs only on CPUs with AVX, where they're x86
	AVX bool
	// disks are what it mounts of StorageClasses, which may be ones that only some nodes reach
	disks []Volume
}

// Spot is a node volumes could go on.
type Spot struct {
	Node nodes.Node
	// Problem says why they can't now, as the end of a sentence about the node, empty when they can
	Problem string
	// away says why nothing new can start there at all, whatever it needs, empty when something can
	away string
	// lacks says what the service needs that the node will never have, empty when it has it all
	lacks string
	// Size is how large the disk its volumes' folders are on is, and Free how much of it is free, in bytes, both 0 while
	// Velrod doesn't know
	Size, Free int64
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
		size, free := disk(health[n.ID].Filesystems)
		lacks := whatLacks(health[n.ID], need)
		out = append(out, Spot{Node: n, away: away, lacks: lacks, Problem: cmp.Or(away, lacks, whyNot(k, asked[k.Name], need)), Size: size, Free: free, label: k.Labels[corev1.LabelHostname]})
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

// whatLacks says what the service needs that the node will never have, as far as Velrod knows.
func whatLacks(h metrics.Health, need Need) string {
	if need.AVX && h.AVX != nil && !*h.AVX {
		return "has a CPU without AVX, or a virtual machine that hides it, which it needs"
	}
	return ""
}

// Unfit are the hostname labels of the cluster's Nodes that will never have what a service needs, for its replica to keep off
// wherever its disks could go. An *Error says so when that's all of them.
func (k *Keeper) Unfit(ctx context.Context, clients kubernetes.Interface, cl clusters.Cluster, need Need) ([]string, error) {
	if !need.AVX {
		return nil, nil
	}
	list, err := k.spots(ctx, clients, cl, need)
	if err != nil {
		return nil, explain(err, "Velrod couldn't read the cluster's nodes")
	}
	return unfit(list)
}

func unfit(list []Spot) ([]string, error) {
	var labels, why []string
	for _, s := range list {
		if s.lacks != "" {
			labels, why = append(labels, s.label), append(why, s.Node.Name+" "+s.lacks)
		}
	}
	if len(labels) > 0 && len(labels) == len(list) {
		return nil, &Error{"No node can run it: " + prose.JoinAnd(why) + "."}
	}
	return labels, nil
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
	for _, v := range need.disks {
		if v.disk != nil && storagevolume.CheckNodeAffinity(v.disk, k.Labels) != nil {
			return fmt.Sprintf("can't reach %s, a disk of %s", v.Name, v.Class)
		}
	}
	return ""
}

// disk is how large the filesystem that foldersPath is on is, and how much of it is free: of those mounted at a folder it's
// in, the deepest.
func disk(filesystems []metrics.Filesystem) (size, free int64) {
	var on *metrics.Filesystem
	for i, f := range filesystems {
		if at := strings.TrimSuffix(f.Path, "/") + "/"; strings.HasPrefix(foldersPath+"/", at) && (on == nil || len(f.Path) > len(on.Path)) {
			on = &filesystems[i]
		}
	}
	if on == nil {
		return 0, 0
	}
	return on.Size, max(on.Size-on.Used, 0)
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

// optionsTimeout bounds what someone waits for
const optionsTimeout = 30 * time.Second

// Class is one of a cluster's StorageClasses.
type Class struct {
	Name string
	// Default is whether the cluster gives its disks to claims that name none, and Grows whether they can grow
	Default, Grows bool
}

// Options are where volumes could go in a cluster.
type Options struct {
	Spots   []Spot
	Classes []Class
}

// Options reads where volumes could go in the cluster now. An *Error, or a *kube.LoginError, says why it couldn't.
func (k *Keeper) Options(ctx context.Context, cl clusters.Cluster) (Options, error) {
	ctx, cancel := context.WithTimeout(ctx, optionsTimeout)
	defer cancel()
	conn, err := k.planes.Connect(ctx, cl, kube.Deployer)
	if err != nil {
		return Options{}, explain(err, "Velrod couldn't read the cluster")
	}
	defer conn.Close()
	var o Options
	if o.Spots, err = k.spots(ctx, conn.Clients, cl, Need{}); err != nil {
		return Options{}, explain(err, "Velrod couldn't read the cluster's nodes")
	}
	classes, err := conn.Clients.StorageV1().StorageClasses().List(ctx, metav1.ListOptions{})
	if err != nil {
		return Options{}, explain(err, "Velrod couldn't read the cluster's storage classes")
	}
	for _, c := range classes.Items {
		o.Classes = append(o.Classes, Class{Name: c.Name, Default: c.Annotations["storageclass.kubernetes.io/is-default-class"] == "true",
			Grows: c.AllowVolumeExpansion != nil && *c.AllowVolumeExpansion})
	}
	slices.SortFunc(o.Classes, func(a, b Class) int { return cmp.Compare(a.Name, b.Name) })
	return o, nil
}

// spots are the cluster's nodes, as somewhere for a service that needs so much.
func (k *Keeper) spots(ctx context.Context, clients kubernetes.Interface, cl clusters.Cluster, need Need) ([]Spot, error) {
	have, err := clients.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	pods, err := clients.CoreV1().Pods(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	health, err := k.health(ctx, cl.ID)
	if err != nil {
		return nil, err
	}
	return spots(cl, have.Items, pods.Items, health, need), nil
}
