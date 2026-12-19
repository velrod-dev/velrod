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

	read := time.Now().UTC().Truncate(time.Second)
	t0 := read.Add(-time.Minute)
	health := metrics.Health{Kubernetes: &metrics.KubernetesNode{Capacity: metrics.Resources{CPUCores: 2, Memory: 2 << 30}}}
	// The cluster runs a Node Velrod doesn't know, which its counts take in
	state := labState(read)
	state.Snapshot.Nodes, state.Snapshot.NodesReady = 3, 2
	// The lab's totals start at its first reading, 10 minutes ago
	started := read.Add(-10 * time.Minute)
	m := &fakeMetrics{states: map[uuid.UUID]metrics.ClusterState{labID: state}, series: metrics.Series{From: started},
		nodesHealth: map[uuid.UUID]metrics.Health{cp.ID: health, worker.ID: health},
		totals:      []metrics.UsagePoint{{At: t0, CPUCores: new(0.375), Memory: new(int64(1536 << 20))}}}
	h := handler(Stores{Clusters: &fakeClusters{list: []clusters.Cluster{lab, staging}}, Metrics: m})

	rec := do(t, h, http.MethodGet, "/api/v1/overview", "")
	var got Overview
	if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("status %d, %v: %s", rec.Code, err, rec.Body)
	}
	if got.Step != 15 || len(got.Clusters) != 2 || !got.To.Equal(got.From.Add(time.Hour)) {
		t.Fatalf("overview %+v", got)
	}
	l := got.Clusters[0]
	if l.Name != "lab" || !l.Collected || l.Problem != nil || l.Nodes != 3 || *l.NodesReady != 2 || !*l.ControlPlaneReady || *l.Workloads != 1 || *l.WorkloadsReady != 0 ||
		*l.Warnings != 1 || *l.CPUCapacity != 4 || *l.MemoryCapacity != 4<<30 || !l.ReadAt.Equal(read) {
		t.Errorf("lab %+v", l)
	}
	// Its nodes' usage together, as the store totals the nodes Velrod reads
	if !l.From.Equal(started) || len(l.Points) != 1 || !l.Points[0].Time.Equal(t0) || *l.Points[0].CPUCores != 0.375 || *l.Points[0].Memory != 1536<<20 ||
		len(m.totalsOf) != 2 || m.totalsOf[0] != cp.ID || m.totalsOf[1] != worker.ID {
		t.Errorf("lab's points %+v, totalled over %v", l.Points, m.totalsOf)
	}
	// A cluster Velrod never read has its nodes and nothing more
	if s := got.Clusters[1]; s.Name != "staging" || s.Collected || s.SetUp || s.Nodes != 1 || s.ReadAt != nil || s.CPUCapacity != nil || len(s.Points) != 0 ||
		!s.From.Equal(got.From) {
		t.Errorf("staging %+v", s)
	}
}
