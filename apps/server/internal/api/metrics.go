package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/metrics"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
)

// MetricsStore reads what Velrod read of nodes and clusters.
type MetricsStore interface {
	Health(ctx context.Context, nodeID uuid.UUID) (metrics.Health, error)
	NodesHealth(ctx context.Context, clusterIDs []uuid.UUID) (map[uuid.UUID]metrics.Health, error)
	Series(ctx context.Context, nodeID uuid.UUID, r metrics.Range, now time.Time) (metrics.Series, error)
	Totals(ctx context.Context, nodeIDs []uuid.UUID, r metrics.Range, now time.Time) (metrics.Series, []metrics.UsagePoint, error)
	ClusterState(ctx context.Context, clusterID uuid.UUID) (metrics.ClusterState, error)
	ClusterStates(ctx context.Context, clusterIDs []uuid.UUID) (map[uuid.UUID]metrics.ClusterState, error)
	LatestSamples(ctx context.Context, nodeIDs []uuid.UUID, now time.Time) (map[uuid.UUID]metrics.Sample, error)
	ClusterSeries(ctx context.Context, clusterID uuid.UUID, r metrics.Range, now time.Time) (metrics.Series, []metrics.NodeSeries, error)
	PodSeries(ctx context.Context, nodeID uuid.UUID, r metrics.Range, now time.Time) (metrics.Series, []metrics.PodSeries, error)
	WorkloadSeries(ctx context.Context, clusterID uuid.UUID, r metrics.Range, now time.Time) (metrics.Series, []metrics.WorkloadSeries, error)
}

// GetNodeHealth returns what Velrod last found of a node, and whether it reads the node now.
func (s *server) GetNodeHealth(ctx context.Context, req GetNodeHealthRequestObject) (GetNodeHealthResponseObject, error) {
	n, err := s.Nodes.Get(ctx, req.NodeID)
	if errors.Is(err, nodes.ErrNotFound) {
		return GetNodeHealth404ApplicationProblemPlusJSONResponse{nodeNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	c, err := s.Clusters.Get(ctx, n.ClusterID)
	if errors.Is(err, clusters.ErrNotFound) {
		// The node went with its cluster since
		return GetNodeHealth404ApplicationProblemPlusJSONResponse{nodeNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	h, err := s.Metrics.Health(ctx, n.ID)
	if err != nil {
		return nil, err
	}
	return GetNodeHealth200JSONResponse(toAPINodeHealth(metrics.Collects(c, n), h, time.Now())), nil
}

func toAPINodeHealth(collected bool, h metrics.Health, now time.Time) NodeHealth {
	out := NodeHealth{Collected: collected, ReadAt: timeOrNil(h.ReadAt), Problem: stringOrNil(h.ProblemAt(collected, now)),
		ProblemSince: timeOrNil(h.ProblemSince), KubernetesReadAt: timeOrNil(h.KubernetesReadAt), BootedAt: timeOrNil(h.BootedAt)}
	if h.Filesystems != nil {
		filesystems := make([]NodeFilesystem, len(h.Filesystems))
		for i, f := range h.Filesystems {
			filesystems[i] = NodeFilesystem{Path: f.Path, Device: f.Device, Type: f.Type, Size: f.Size, Used: f.Used}
			if f.Inodes > 0 {
				filesystems[i].Inodes, filesystems[i].InodesUsed = &f.Inodes, &f.InodesUsed
			}
		}
		out.Filesystems = &filesystems
	}
	if k := h.Kubernetes; k != nil {
		conditions := make([]NodeCondition, len(k.Conditions))
		for i, c := range k.Conditions {
			conditions[i] = NodeCondition{Type: c.Type, Status: NodeConditionStatus(c.Status), Since: c.Since,
				Reason: stringOrNil(c.Reason), Message: stringOrNil(strings.TrimSpace(c.Message))}
		}
		out.Kubernetes = &KubernetesNode{
			Conditions:       conditions,
			Capacity:         toAPIResources(k.Capacity),
			Allocatable:      toAPIResources(k.Allocatable),
			Unschedulable:    k.Unschedulable,
			KubeletVersion:   k.KubeletVersion,
			KernelVersion:    k.KernelVersion,
			OsImage:          k.OSImage,
			ContainerRuntime: k.ContainerRuntime,
			Architecture:     k.Architecture,
			UserNamespaces:   k.UserNamespaces,
		}
	}
	return out
}

func toAPIResources(r metrics.Resources) NodeResources {
	return NodeResources{CPUCores: r.CPUCores, Memory: r.Memory, EphemeralStorage: r.EphemeralStorage, Pods: r.Pods}
}

// metricsRange is the range asked for, 1 hour unless one is, or a problem saying it isn't one Velrod offers.
func metricsRange(asked *MetricsRange) (MetricsRange, *Problem) {
	r := N1H
	if asked != nil {
		r = *asked
	}
	if !r.Valid() {
		p := problem(http.StatusBadRequest, "Unknown range", "The range is one of 1h, 6h, 24h, 7d or 30d.")
		return r, &p
	}
	return r, nil
}

// GetNodeMetrics returns a node's samples over a range, averaged over its steps.
func (s *server) GetNodeMetrics(ctx context.Context, req GetNodeMetricsRequestObject) (GetNodeMetricsResponseObject, error) {
	r, p := metricsRange(req.Params.Range)
	if p != nil {
		return GetNodeMetrics400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(*p)}, nil
	}
	n, err := s.Nodes.Get(ctx, req.NodeID)
	if errors.Is(err, nodes.ErrNotFound) {
		return GetNodeMetrics404ApplicationProblemPlusJSONResponse{nodeNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	series, err := s.Metrics.Series(ctx, n.ID, metrics.Range(r), time.Now())
	if err != nil {
		return nil, err
	}
	out := NodeMetrics{Range: r, Step: int(series.Step / time.Second), From: series.From, To: series.To,
		Points: make([]NodeMetricsPoint, len(series.Points))}
	for i, p := range series.Points {
		out.Points[i] = NodeMetricsPoint{
			Time:                    p.At,
			CPUCores:                p.CPUCores,
			CPUCoresPeak:            p.CPUCoresPeak,
			MemoryWorkingSet:        p.MemoryWorkingSet,
			MemoryWorkingSetPeak:    p.MemoryWorkingSetPeak,
			MemoryAvailable:         p.MemoryAvailable,
			SwapUsed:                p.SwapUsed,
			FilesystemUsed:          p.FilesystemUsed,
			FilesystemCapacity:      p.FilesystemCapacity,
			ImageFilesystemUsed:     p.ImageFilesystemUsed,
			ImageFilesystemCapacity: p.ImageFilesystemCapacity,
			NetworkReceive:          p.NetworkReceive,
			NetworkTransmit:         p.NetworkTransmit,
			NetworkErrors:           p.NetworkErrors,
			Processes:               p.Processes,
			ProcessesMax:            p.ProcessesMax,
			CPUPressure:             p.CPUPressure,
			MemoryPressure:          p.MemoryPressure,
			IoPressure:              p.IOPressure,
			Load:                    p.Load,
			CPUIOWait:               p.CPUIOWait,
			CPUSteal:                p.CPUSteal,
			CPUBusiestCore:          p.CPUBusiestCore,
			DiskRead:                p.DiskRead,
			DiskWritten:             p.DiskWritten,
			DiskReads:               p.DiskReads,
			DiskWrites:              p.DiskWrites,
			DiskBusy:                p.DiskBusy,
			NetworkDrops:            p.NetworkDrops,
		}
	}
	return GetNodeMetrics200JSONResponse(out), nil
}

// GetClusterState returns what Velrod last read of a cluster as a whole.
func (s *server) GetClusterState(ctx context.Context, req GetClusterStateRequestObject) (GetClusterStateResponseObject, error) {
	c, err := s.Clusters.Get(ctx, req.ClusterID)
	if errors.Is(err, clusters.ErrNotFound) {
		return GetClusterState404ApplicationProblemPlusJSONResponse{clusterNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	st, err := s.Metrics.ClusterState(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	out := ClusterState{Collected: metrics.CollectsCluster(c), ReadAt: timeOrNil(st.ReadAt), ProblemSince: timeOrNil(st.ProblemSince),
		Problem: stringOrNil(st.ProblemAt(metrics.CollectsCluster(c), time.Now()))}
	if snap := st.Snapshot; snap != nil {
		out.Nodes, out.NodesReady = &snap.Nodes, &snap.NodesReady
		cp := ClusterControlPlane{Ready: snap.ControlPlane.Ready, FailedChecks: snap.ControlPlane.FailedChecks,
			Components: make([]ControlPlaneComponent, len(snap.ControlPlane.Components))}
		for i, c := range snap.ControlPlane.Components {
			cp.Components[i] = ControlPlaneComponent{Name: c.Name, Node: c.Node, Ready: c.Ready}
		}
		out.ControlPlane = &cp
		workloads := make([]Workload, len(snap.Workloads))
		for i, w := range snap.Workloads {
			workloads[i] = Workload{Kind: WorkloadKind(w.Kind), Namespace: w.Namespace, Name: w.Name, Desired: w.Desired, Ready: w.Ready,
				Pods: w.Pods, Restarts: w.Restarts, CPUCores: w.CPUCores, Memory: w.Memory}
		}
		out.Workloads = &workloads
		events := make([]ClusterEvent, len(snap.Events))
		for i, e := range snap.Events {
			events[i] = ClusterEvent{At: e.At, Count: e.Count, Namespace: stringOrNil(e.Namespace), Kind: e.Kind, Name: e.Name,
				Reason: e.Reason, Message: e.Message}
		}
		out.Events = &events
	}
	return GetClusterState200JSONResponse(out), nil
}

// GetClusterMetrics returns each of a cluster's nodes' CPU and memory over a range, in the order the cluster lists them.
func (s *server) GetClusterMetrics(ctx context.Context, req GetClusterMetricsRequestObject) (GetClusterMetricsResponseObject, error) {
	r, p := metricsRange(req.Params.Range)
	if p != nil {
		return GetClusterMetrics400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(*p)}, nil
	}
	c, err := s.Clusters.Get(ctx, req.ClusterID)
	if errors.Is(err, clusters.ErrNotFound) {
		return GetClusterMetrics404ApplicationProblemPlusJSONResponse{clusterNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	now := time.Now()
	bounds, series, err := s.Metrics.ClusterSeries(ctx, c.ID, metrics.Range(r), now)
	if err != nil {
		return nil, err
	}
	health, err := s.Metrics.NodesHealth(ctx, []uuid.UUID{c.ID})
	if err != nil {
		return nil, err
	}
	byNode := make(map[uuid.UUID][]metrics.Point, len(series))
	for _, n := range series {
		byNode[n.Key] = n.Points
	}
	out := ClusterMetrics{Range: r, Step: int(bounds.Step / time.Second), From: bounds.From, To: bounds.To, Nodes: make([]ClusterNodeMetrics, len(c.Nodes))}
	for i, n := range c.Nodes {
		points := make([]ClusterNodePoint, len(byNode[n.ID]))
		for j, p := range byNode[n.ID] {
			points[j] = ClusterNodePoint{Time: p.At, CPUCores: p.CPUCores, MemoryWorkingSet: p.MemoryWorkingSet, MemoryAvailable: p.MemoryAvailable}
		}
		out.Nodes[i] = ClusterNodeMetrics{NodeID: n.ID, Points: points}
		if k := health[n.ID].Kubernetes; k != nil {
			out.Nodes[i].CPUCapacity, out.Nodes[i].MemoryCapacity = &k.Capacity.CPUCores, &k.Capacity.Memory
		}
	}
	return GetClusterMetrics200JSONResponse(out), nil
}

// GetNodePods returns the Pods on a node, as Velrod last read its cluster, with what each used over a range.
func (s *server) GetNodePods(ctx context.Context, req GetNodePodsRequestObject) (GetNodePodsResponseObject, error) {
	r, p := metricsRange(req.Params.Range)
	if p != nil {
		return GetNodePods400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(*p)}, nil
	}
	n, err := s.Nodes.Get(ctx, req.NodeID)
	if errors.Is(err, nodes.ErrNotFound) {
		return GetNodePods404ApplicationProblemPlusJSONResponse{nodeNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	st, err := s.Metrics.ClusterState(ctx, n.ClusterID)
	if err != nil {
		return nil, err
	}
	bounds, series, err := s.Metrics.PodSeries(ctx, n.ID, metrics.Range(r), time.Now())
	if err != nil {
		return nil, err
	}
	history := make(map[metrics.PodKey][]metrics.UsagePoint, len(series))
	for _, ps := range series {
		history[ps.Key] = ps.Points
	}
	out := NodePods{ReadAt: timeOrNil(st.ReadAt), Range: r, Step: int(bounds.Step / time.Second), From: bounds.From, To: bounds.To, Pods: []Pod{}}
	if st.Snapshot != nil {
		for _, p := range st.Snapshot.Pods {
			if p.Node == n.Name {
				out.Pods = append(out.Pods, Pod{Namespace: p.Namespace, Name: p.Name, WorkloadKind: stringOrNil(p.WorkloadKind),
					WorkloadName: stringOrNil(p.WorkloadName), Phase: p.Phase, Ready: p.Ready, Containers: p.Containers,
					ReadyContainers: p.ReadyContainers, Restarts: p.Restarts, Reason: stringOrNil(p.Reason), StartedAt: timeOrNil(p.StartedAt),
					CPUCores: p.CPUCores, Memory: p.Memory, Points: toAPIUsage(history[metrics.PodKey{Namespace: p.Namespace, Name: p.Name}])})
			}
		}
	}
	return GetNodePods200JSONResponse(out), nil
}

// GetWorkloadMetrics returns what each of a cluster's workloads used over a range.
func (s *server) GetWorkloadMetrics(ctx context.Context, req GetWorkloadMetricsRequestObject) (GetWorkloadMetricsResponseObject, error) {
	r, p := metricsRange(req.Params.Range)
	if p != nil {
		return GetWorkloadMetrics400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(*p)}, nil
	}
	c, err := s.Clusters.Get(ctx, req.ClusterID)
	if errors.Is(err, clusters.ErrNotFound) {
		return GetWorkloadMetrics404ApplicationProblemPlusJSONResponse{clusterNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	bounds, series, err := s.Metrics.WorkloadSeries(ctx, c.ID, metrics.Range(r), time.Now())
	if err != nil {
		return nil, err
	}
	out := WorkloadMetrics{Range: r, Step: int(bounds.Step / time.Second), From: bounds.From, To: bounds.To, Workloads: make([]WorkloadSeries, 0, len(series))}
	for _, w := range series {
		// The kinds Velrod reads as workloads; a Pod's own controller, such as a Job, isn't one
		if kind := WorkloadKind(w.Key.Kind); kind.Valid() {
			out.Workloads = append(out.Workloads, WorkloadSeries{Kind: kind, Namespace: w.Key.Namespace, Name: w.Key.Name, Points: toAPIUsage(w.Points)})
		}
	}
	return GetWorkloadMetrics200JSONResponse(out), nil
}

func toAPIUsage(points []metrics.UsagePoint) []UsagePoint {
	out := make([]UsagePoint, len(points))
	for i, p := range points {
		out[i] = UsagePoint{Time: p.At, CPUCores: p.CPUCores, Memory: p.Memory, NetworkReceive: p.NetworkReceive,
			NetworkTransmit: p.NetworkTransmit, Disk: p.Disk}
	}
	return out
}

func timeOrNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func stringOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
