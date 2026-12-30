// Package metrics reads every set-up cluster's nodes for what they use, every 15 seconds, and keeps it in Postgres.
// It reaches each node's kubelet, and the cluster's API server, through the SSH login Velrod already has to the node,
// as a read-only account it keeps in the cluster, which may read the kubelet's stats and nothing else of its API. Over
// the same login it reads what the kubelet doesn't report from the node itself, as the login's own user.
package metrics

import (
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/prose"
)

// Interval is how often Velrod reads each node.
const Interval = 15 * time.Second

// Retention is how long Velrod keeps every read of a node, and then their 5-minute averages; and the same of each
// Pod, which it reads once a minute, then 2-hour averages of those.
const (
	RawRetention            = 48 * time.Hour
	AverageRetention        = 30 * 24 * time.Hour
	PodRawRetention         = 24 * time.Hour
	PodAverageRetention     = 7 * 24 * time.Hour
	PodLongAverageRetention = 30 * 24 * time.Hour
)

// Sample is one read of a node. Each field is nil when the kubelet or the node didn't report it, and rates are nil on
// the first read after Velrod logs in to the node, as they're averages since the read before.
type Sample struct {
	NodeID uuid.UUID
	At     time.Time
	// CPUCores is how many cores' worth of time the node used
	CPUCores *float64
	// MemoryWorkingSet is the memory the node can't free, which the kubelet evicts Pods by; MemoryAvailable is the rest
	MemoryWorkingSet, MemoryAvailable *int64
	SwapUsed                          *int64
	// Filesystem is the node's root filesystem, and ImageFilesystem the container runtime's, which may be the same one
	FilesystemUsed, FilesystemCapacity           *int64
	ImageFilesystemUsed, ImageFilesystemCapacity *int64
	// NetworkReceive and NetworkTransmit are bytes a second, NetworkErrors errors a second, over the node's interfaces
	NetworkReceive, NetworkTransmit, NetworkErrors *float64
	Processes, ProcessesMax                        *int32
	// The share of the time some tasks waited for the CPU, memory or I/O, from 0 to 1 (Linux's pressure stall information)
	CPUPressure, MemoryPressure, IOPressure *float64

	// The rest Velrod reads from the node itself. Load is the 1-minute load average: how many tasks ran or waited to
	Load *float64
	// CPUIOWait and CPUSteal are how many cores' worth of time sat waiting for I/O, and went to other virtual machines
	// on the node's host; CPUBusiestCore is the share of the time the busiest core was busy, from 0 to 1
	CPUIOWait, CPUSteal, CPUBusiestCore *float64
	// DiskRead and DiskWritten are bytes a second, and DiskReads and DiskWrites operations a second, over the node's
	// disks; DiskBusy is the share of the time the busiest disk had I/O under way
	DiskRead, DiskWritten, DiskReads, DiskWrites, DiskBusy *float64
	// NetworkDrops is packets a second the node's physical network interfaces dropped
	NetworkDrops *float64
}

// Health is what Velrod last found of a node.
type Health struct {
	// ReadAt is when Velrod last read the node's kubelet, zero if it never has
	ReadAt time.Time
	// Problem says why the latest try failed, since ProblemSince, and is empty once one works
	Problem      string
	ProblemSince time.Time
	// Kubernetes is the node's Node, as the API server last gave it at KubernetesReadAt; nil until Velrod has read it
	Kubernetes       *KubernetesNode
	KubernetesReadAt time.Time
	// BootedAt is when the node last started, and Filesystems its local filesystems, as Velrod last read them
	BootedAt    time.Time
	Filesystems []Filesystem
	// AVX is whether its CPU has AVX, nil until Velrod has read it, and for one that isn't x86
	AVX *bool
}

// overdueReads is how many reads in a row Velrod may miss before what it last read counts as out of date.
const overdueReads = 3

// ProblemAt says why what Velrod has of the node isn't current at now: why its latest try failed, or, while Velrod
// reads the node, as collected says, that it hasn't lately, as when its worker stopped. Empty while it's current.
func (h Health) ProblemAt(collected bool, now time.Time) string {
	return problemAt(h.Problem, h.ReadAt, Interval, collected, now)
}

// ProblemAt says why what Velrod has of the cluster isn't current at now, as Health's does of a node.
func (st ClusterState) ProblemAt(collected bool, now time.Time) string {
	return problemAt(st.Problem, st.ReadAt, StateInterval, collected, now)
}

func problemAt(problem string, readAt time.Time, every time.Duration, collected bool, now time.Time) string {
	if problem != "" || !collected || readAt.IsZero() || now.Sub(readAt) <= overdueReads*every {
		return problem
	}
	often := prose.Plural(int(every/time.Second), "second", "seconds")
	if every%time.Minute == 0 {
		often = prose.Plural(int(every/time.Minute), "minute", "minutes")
	}
	return "Velrod reads it every " + strings.TrimPrefix(often, "1 ") + ", but hasn't lately: its worker may have stopped."
}

// Filesystem is one of a node's local filesystems, where it's mounted.
type Filesystem struct {
	Path   string `json:"path"`
	Device string `json:"device"`
	Type   string `json:"type"`
	// Size and Used are bytes; Inodes and InodesUsed are 0 for a filesystem without inodes, such as vfat
	Size       int64 `json:"size"`
	Used       int64 `json:"used"`
	Inodes     int64 `json:"inodes"`
	InodesUsed int64 `json:"inodesUsed"`
}

// KubernetesNode is what a node's Node says of it.
type KubernetesNode struct {
	Conditions  []Condition `json:"conditions"`
	Capacity    Resources   `json:"capacity"`
	Allocatable Resources   `json:"allocatable"`
	// Unschedulable is whether the node is cordoned, so no new Pods go to it
	Unschedulable    bool   `json:"unschedulable"`
	KubeletVersion   string `json:"kubeletVersion"`
	KernelVersion    string `json:"kernelVersion"`
	OSImage          string `json:"osImage"`
	ContainerRuntime string `json:"containerRuntime"`
	Architecture     string `json:"architecture"`
	// UserNamespaces is whether the node can run Pods in user namespaces of their own
	UserNamespaces bool `json:"userNamespaces"`
}

// Ready reports whether the Node's Ready condition is True.
func (k *KubernetesNode) Ready() bool {
	for _, c := range k.Conditions {
		if c.Type == "Ready" {
			return c.Status == "True"
		}
	}
	return false
}

// Condition is one of a Node's conditions, such as Ready or MemoryPressure.
type Condition struct {
	Type string `json:"type"`
	// Status is True, False or Unknown
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message,omitempty"`
	// Since is when the status last changed
	Since time.Time `json:"since"`
}

// PodKey names a Pod by its namespace and name.
type PodKey struct{ Namespace, Name string }

// WorkloadKey names a workload by its kind, namespace and name.
type WorkloadKey struct{ Kind, Namespace, Name string }

// Keyed is one thing's points over a range, by the key that names it: a node's, a Pod's or a workload's.
type Keyed[K comparable, P any] struct {
	Key    K
	Points []P
}

// The series Velrod reads over a range: a node's CPU and memory, for its cluster's page, a Pod's usage, and a
// workload's Pods' usage together.
type (
	NodeSeries     = Keyed[uuid.UUID, Point]
	PodSeries      = Keyed[PodKey, UsagePoint]
	WorkloadSeries = Keyed[WorkloadKey, UsagePoint]
)

// Resources are a node's resources, all of them or those Pods may have.
type Resources struct {
	CPUCores         float64 `json:"cpuCores"`
	Memory           int64   `json:"memory"`
	EphemeralStorage int64   `json:"ephemeralStorage"`
	Pods             int64   `json:"pods"`
}
