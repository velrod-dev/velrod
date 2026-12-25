package api

import (
	"context"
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
	read, err := s.readAll(ctx, list)
	if err != nil {
		return nil, err
	}
	expiry, err := s.Certificates.FirstExpiry(ctx, idsOf(list))
	if err != nil {
		return nil, err
	}
	out := Overview{Step: int(bounds.Step / time.Second), From: bounds.From, To: bounds.To, Clusters: make([]ClusterSummary, len(list))}
	for i, c := range list {
		if out.Clusters[i], err = s.summarize(ctx, c, read, now, bounds.From); err != nil {
			return nil, err
		}
		out.Clusters[i].CertificatesExpireAt = timeOrNil(expiry[c.ID])
	}
	return GetOverview200JSONResponse(out), nil
}

func idsOf(list []clusters.Cluster) []uuid.UUID {
	ids := make([]uuid.UUID, len(list))
	for i, c := range list {
		ids[i] = c.ID
	}
	return ids
}

// readings are what Velrod last read of the clusters as wholes, by cluster, and of their nodes, by node.
type readings struct {
	states map[uuid.UUID]metrics.ClusterState
	health map[uuid.UUID]metrics.Health
}

// readAll reads what Velrod last read of every cluster in list and of each of their nodes, all of them at once.
func (s *server) readAll(ctx context.Context, list []clusters.Cluster) (readings, error) {
	ids := idsOf(list)
	states, err := s.Metrics.ClusterStates(ctx, ids)
	if err != nil {
		return readings{}, err
	}
	health, err := s.Metrics.NodesHealth(ctx, ids)
	return readings{states, health}, err
}

// summarize is a cluster at a glance: as Velrod last read it, its nodes' capacity, and their usage together over the
// last hour, which starts at from.
func (s *server) summarize(ctx context.Context, c clusters.Cluster, read readings, now, from time.Time) (ClusterSummary, error) {
	sum := ClusterSummary{ID: c.ID, Name: c.Name, SetUp: c.SetUp, Collected: metrics.CollectsCluster(c), Deleting: c.Deleting,
		Nodes: len(c.Nodes), From: from, Points: []UsagePoint{}}
	st := read.states[c.ID]
	sum.ReadAt, sum.Problem = timeOrNil(st.ReadAt), stringOrNil(st.ProblemAt(sum.Collected, now))
	if snap := st.Snapshot; snap != nil {
		ready := 0
		for _, w := range snap.Workloads {
			if w.Ready >= w.Desired {
				ready++
			}
		}
		warnings := len(snap.Events)
		// The cluster's Nodes, which count those it ready from, rather than the nodes Velrod knows, which may differ
		sum.Nodes, sum.NodesReady, sum.ControlPlaneReady, sum.Workloads, sum.WorkloadsReady, sum.Warnings =
			snap.Nodes, &snap.NodesReady, &snap.ControlPlane.Ready, new(len(snap.Workloads)), &ready, &warnings
	}
	if st.ReadAt.IsZero() && !sum.Collected {
		return sum, nil
	}

	// The nodes Velrod reads, whose capacity counts once it knows every one's
	var collected []uuid.UUID
	var cpu float64
	var memory int64
	known := true
	for _, n := range c.Nodes {
		if !metrics.Collects(c, n) {
			continue
		}
		collected = append(collected, n.ID)
		if k := read.health[n.ID].Kubernetes; k != nil {
			cpu, memory = cpu+k.Capacity.CPUCores, memory+k.Capacity.Memory
		} else {
			known = false
		}
	}
	if known && len(collected) > 0 {
		sum.CPUCapacity, sum.MemoryCapacity = &cpu, &memory
	}
	usage, totals, err := s.Metrics.Totals(ctx, collected, metrics.RangeHour, now)
	sum.From, sum.Points = usage.From, toAPIUsage(totals)
	return sum, err
}

// ListNodes returns every node with what Velrod last read of it, grouped by cluster as the clusters list them.
func (s *server) ListNodes(ctx context.Context, _ ListNodesRequestObject) (ListNodesResponseObject, error) {
	list, err := s.Clusters.List(ctx)
	if err != nil {
		return nil, err
	}
	var ids []uuid.UUID
	for _, c := range list {
		for _, n := range c.Nodes {
			ids = append(ids, n.ID)
		}
	}
	now := time.Now()
	latest, err := s.Metrics.LatestSamples(ctx, ids, now)
	if err != nil {
		return nil, err
	}
	read, err := s.readAll(ctx, list)
	if err != nil {
		return nil, err
	}
	items := make([]NodeSummary, 0, len(ids))
	for _, c := range list {
		pods := unfinishedPods(read.states[c.ID].Snapshot)
		for _, n := range c.Nodes {
			sum := NodeSummary{Node: toAPINode(n), Health: toAPINodeHealth(metrics.Collects(c, n), read.health[n.ID], now)}
			if p, ok := latest[n.ID]; ok {
				sum.Latest = &ClusterNodePoint{Time: p.At, CPUCores: p.CPUCores, MemoryWorkingSet: p.MemoryWorkingSet, MemoryAvailable: p.MemoryAvailable}
			}
			if pods != nil {
				sum.Pods = new(pods[n.Name])
			}
			items = append(items, sum)
		}
	}
	return ListNodes200JSONResponse{Items: items}, nil
}

// unfinishedPods counts the Pods on each Node, by its name, that haven't succeeded or failed, which are those its
// allocatable Pods bound; nil until Velrod has read the cluster.
func unfinishedPods(snap *metrics.Snapshot) map[string]int {
	if snap == nil {
		return nil
	}
	count := map[string]int{}
	for _, p := range snap.Pods {
		if p.Node != "" && p.Phase != "Succeeded" && p.Phase != "Failed" {
			count[p.Node]++
		}
	}
	return count
}
