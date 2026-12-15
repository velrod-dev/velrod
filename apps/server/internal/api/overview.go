package api

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/metrics"
)

// GetOverview summarizes every cluster, as the home page shows them.
func (s *server) GetOverview(ctx context.Context, _ GetOverviewRequestObject) (GetOverviewResponseObject, error) {
	list, err := s.Clusters.List(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	bounds, err := metrics.Bounds(metrics.RangeHour, now)
	if err != nil {
		return nil, err
	}
	out := Overview{Step: int(bounds.Step / time.Second), From: bounds.From, To: bounds.To, Clusters: make([]ClusterSummary, len(list))}
	for i, c := range list {
		if out.Clusters[i], err = s.summarize(ctx, c, now); err != nil {
			return nil, err
		}
	}
	return GetOverview200JSONResponse(out), nil
}

// summarize is a cluster at a glance: as Velrod last read it, its nodes' capacity, and their usage together over the
// last hour.
func (s *server) summarize(ctx context.Context, c clusters.Cluster, now time.Time) (ClusterSummary, error) {
	sum := ClusterSummary{ID: c.ID, Name: c.Name, SetUp: c.SetUp, Collected: metrics.CollectsCluster(c), Deleting: c.Deleting,
		Nodes: len(c.Nodes), Points: []UsagePoint{}}
	st, err := s.Metrics.ClusterState(ctx, c.ID)
	if err != nil {
		return sum, err
	}
	sum.ReadAt, sum.Problem = timeOrNil(st.ReadAt), stringOrNil(st.Problem)
	if snap := st.Snapshot; snap != nil {
		ready := 0
		for _, w := range snap.Workloads {
			if w.Ready >= w.Desired {
				ready++
			}
		}
		warnings := len(snap.Events)
		sum.NodesReady, sum.ControlPlaneReady, sum.Workloads, sum.WorkloadsReady, sum.Warnings =
			&snap.NodesReady, &snap.ControlPlane.Ready, new(len(snap.Workloads)), &ready, &warnings
	}
	if st.ReadAt.IsZero() && !sum.Collected {
		return sum, nil
	}

	// The nodes Velrod reads, whose capacity counts once it knows every one's
	read := map[uuid.UUID]bool{}
	var cpu float64
	var memory int64
	known := true
	for _, n := range c.Nodes {
		if !metrics.Collects(c, n) {
			continue
		}
		read[n.ID] = true
		h, err := s.Metrics.Health(ctx, n.ID)
		if err != nil {
			return sum, err
		}
		if h.Kubernetes == nil {
			known = false
			continue
		}
		cpu += h.Kubernetes.Capacity.CPUCores
		memory += h.Kubernetes.Capacity.Memory
	}
	if known && len(read) > 0 {
		sum.CPUCapacity, sum.MemoryCapacity = &cpu, &memory
	}

	// Together only at the steps every node Velrod reads has a sample, so a node missing doesn't read as a dip
	_, series, err := s.Metrics.ClusterSeries(ctx, c.ID, metrics.RangeHour, now)
	if err != nil {
		return sum, err
	}
	type total struct {
		cpu    float64
		memory int64
		nodes  int
	}
	totals := map[time.Time]*total{}
	var times []time.Time
	for _, n := range series {
		if !read[n.NodeID] {
			continue
		}
		for _, p := range n.Points {
			if p.CPUCores == nil || p.MemoryWorkingSet == nil {
				continue
			}
			t := totals[p.At]
			if t == nil {
				t = &total{}
				totals[p.At] = t
				times = append(times, p.At)
			}
			t.cpu += *p.CPUCores
			t.memory += *p.MemoryWorkingSet
			t.nodes++
		}
	}
	slices.SortFunc(times, func(a, b time.Time) int { return a.Compare(b) })
	for _, at := range times {
		if t := totals[at]; t.nodes == len(read) {
			sum.Points = append(sum.Points, UsagePoint{Time: at, CPUCores: new(t.cpu), Memory: new(t.memory)})
		}
	}
	return sum, nil
}
