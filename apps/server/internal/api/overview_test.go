package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/metrics"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
)

func TestGetOverview(t *testing.T) {
	labID := uuid.New()
	cp := nodes.Node{ID: uuid.New(), ClusterID: labID, Role: nodes.RoleControlPlane, Name: "cp-1"}
	worker := nodes.Node{ID: uuid.New(), ClusterID: labID, Role: nodes.RoleWorker, Name: "worker-1"}
	staging := clusters.Cluster{ID: uuid.New(), Name: "staging", Nodes: []nodes.Node{{ID: uuid.New(), Name: "cp-9"}}}
	lab := clusters.Cluster{ID: labID, Name: "lab", SetUp: true, Nodes: []nodes.Node{cp, worker}}

	read := time.Date(2026, 12, 15, 13, 14, 0, 0, time.UTC)
	t0 := read.Add(-time.Minute)
	point := func(at time.Time, cpu float64, memory int64) metrics.Point {
		return metrics.Point{Sample: metrics.Sample{At: at, CPUCores: &cpu, MemoryWorkingSet: &memory}}
	}
	// The worker missed the second step, which so has no total
	m := &fakeMetrics{states: map[uuid.UUID]metrics.ClusterState{labID: labState(read)},
		health: metrics.Health{Kubernetes: &metrics.KubernetesNode{Capacity: metrics.Resources{CPUCores: 2, Memory: 2 << 30}}},
		nodes: []metrics.NodeSeries{
			{NodeID: cp.ID, Points: []metrics.Point{point(t0, 0.25, 1<<30), point(t0.Add(15*time.Second), 0.5, 1<<30)}},
			{NodeID: worker.ID, Points: []metrics.Point{point(t0, 0.125, 512<<20)}},
		}}
	h := handler(Stores{Clusters: &fakeClusters{list: []clusters.Cluster{lab, staging}}, Metrics: m})

	rec := do(t, h, http.MethodGet, "/api/v1/overview", "")
	var got Overview
	if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("status %d, %v: %s", rec.Code, err, rec.Body)
	}
	if got.Step != 15 || len(got.Clusters) != 2 {
		t.Fatalf("overview %+v", got)
	}
	l := got.Clusters[0]
	if l.Name != "lab" || !l.Collected || l.Nodes != 2 || *l.NodesReady != 1 || !*l.ControlPlaneReady || *l.Workloads != 1 || *l.WorkloadsReady != 0 ||
		*l.Warnings != 1 || *l.CPUCapacity != 4 || *l.MemoryCapacity != 4<<30 || !l.ReadAt.Equal(read) {
		t.Errorf("lab %+v", l)
	}
	if len(l.Points) != 1 || !l.Points[0].Time.Equal(t0) || *l.Points[0].CPUCores != 0.375 || *l.Points[0].Memory != 1536<<20 {
		t.Errorf("lab's points %+v", l.Points)
	}
	// A cluster Velrod never read has its nodes and nothing more
	if s := got.Clusters[1]; s.Name != "staging" || s.Collected || s.SetUp || s.Nodes != 1 || s.ReadAt != nil || s.CPUCapacity != nil || len(s.Points) != 0 {
		t.Errorf("staging %+v", s)
	}
}
