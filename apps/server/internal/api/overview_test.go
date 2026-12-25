package api

import (
	"encoding/json"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/metrics"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
)

func TestGetOverview(t *testing.T) {
	labID := uuid.New()
	cp := nodes.Node{ID: uuid.New(), ClusterID: labID, Role: nodes.RoleControlPlane, Status: nodes.StatusSetUp, Name: "cp-1"}
	worker := nodes.Node{ID: uuid.New(), ClusterID: labID, Role: nodes.RoleWorker, Status: nodes.StatusSetUp, Name: "worker-1"}
	staging := clusters.Cluster{ID: uuid.New(), Name: "staging", Nodes: []nodes.Node{{ID: uuid.New(), Name: "cp-9"}}}
	// A worker still joining, which has no Node to read, leaves the totals and capacity to the rest
	joining := nodes.Node{ID: uuid.New(), ClusterID: labID, Role: nodes.RoleWorker, Status: nodes.StatusChecksFailed, Name: "worker-2"}
	lab := clusters.Cluster{ID: labID, Name: "lab", SetUp: true, Nodes: []nodes.Node{cp, worker, joining}}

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
	h := handler(Stores{Clusters: &fakeClusters{list: []clusters.Cluster{lab, staging}}, Metrics: m,
		Certificates: &fakeCertificates{first: map[uuid.UUID]time.Time{labID: read.AddDate(0, 1, 0)}}})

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
		*l.Warnings != 1 || *l.CPUCapacity != 4 || *l.MemoryCapacity != 4<<30 || !l.ReadAt.Equal(read) || !l.CertificatesExpireAt.Equal(read.AddDate(0, 1, 0)) {
		t.Errorf("lab %+v", l)
	}
	// Its nodes' usage together, as the store totals the nodes Velrod reads
	if !l.From.Equal(started) || len(l.Points) != 1 || !l.Points[0].Time.Equal(t0) || *l.Points[0].CPUCores != 0.375 || *l.Points[0].Memory != 1536<<20 ||
		len(m.totalsOf) != 2 || m.totalsOf[0] != cp.ID || m.totalsOf[1] != worker.ID {
		t.Errorf("lab's points %+v, totalled over %v", l.Points, m.totalsOf)
	}
	// A cluster Velrod never read has its nodes and nothing more
	if s := got.Clusters[1]; s.Name != "staging" || s.Collected || s.SetUp || s.Nodes != 1 || s.ReadAt != nil || s.CPUCapacity != nil || s.CertificatesExpireAt != nil || len(s.Points) != 0 ||
		!s.From.Equal(got.From) {
		t.Errorf("staging %+v", s)
	}
}

func TestListNodes(t *testing.T) {
	// In UTC, as stores give times from the database, whose pool reads them so
	created := time.Date(2026, 12, 2, 10, 0, 0, 0, time.FixedZone("UTC+3", 3*60*60)).UTC()
	prodID := uuid.New()
	cp := nodes.Node{ID: uuid.New(), ClusterID: prodID, ClusterName: "prod", Role: nodes.RoleControlPlane, Status: nodes.StatusSetUp, Name: "cp-1",
		Address: "10.0.0.1", SSHPort: 22, SSHUser: "root", InternalIP: netip.MustParseAddr("192.168.1.10"), CreatedAt: created}
	worker := nodes.Node{ID: uuid.New(), ClusterID: prodID, ClusterName: "prod", Role: nodes.RoleWorker, Status: nodes.StatusRollingBack, Removing: true,
		Name: "worker-1", Address: "10.0.0.2", SSHPort: 2222, SSHUser: "admin", CreatedAt: created}
	staging := clusters.Cluster{ID: uuid.New(), Name: "staging", Nodes: []nodes.Node{{ID: uuid.New(), Name: "cp-9", Role: nodes.RoleControlPlane, Status: nodes.StatusChecked}}}
	prod := clusters.Cluster{ID: prodID, Name: "prod", SetUp: true, Nodes: []nodes.Node{cp, worker}}

	read := time.Now().UTC().Truncate(time.Second)
	state := labState(read)
	// A finished Pod no longer counts against the node's allocatable Pods
	state.Snapshot.Pods = append(state.Snapshot.Pods, metrics.Pod{Namespace: "default", Name: "migrate", Node: "cp-1", Phase: "Succeeded"})
	m := &fakeMetrics{states: map[uuid.UUID]metrics.ClusterState{prodID: state},
		nodesHealth: map[uuid.UUID]metrics.Health{cp.ID: {ReadAt: read, Kubernetes: &metrics.KubernetesNode{KubeletVersion: "v1.37.4"}}},
		latest:      map[uuid.UUID]metrics.Sample{cp.ID: {NodeID: cp.ID, At: read, CPUCores: new(0.25), MemoryWorkingSet: new(int64(1 << 30))}}}
	rec := do(t, handler(Stores{Clusters: &fakeClusters{list: []clusters.Cluster{prod, staging}}, Metrics: m}), http.MethodGet, "/api/v1/nodes", "")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	var got struct {
		Items []struct {
			Node   map[string]any `json:"node"`
			Health NodeHealth     `json:"health"`
			Latest *ClusterNodePoint
			Pods   *int
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Items) != 3 || got.Items[0].Node["name"] != "cp-1" || got.Items[1].Node["sshPort"] != float64(2222) || got.Items[2].Node["name"] != "cp-9" {
		t.Fatalf("items = %+v", got.Items)
	}
	n := got.Items[0].Node
	for _, key := range []string{"id", "clusterId", "clusterName", "role", "status", "removing", "name", "address", "sshPort", "sshUser", "internalIp", "createdAt"} {
		if _, ok := n[key]; !ok {
			t.Errorf("node is missing %q: %v", key, n)
		}
	}
	if n["role"] != "control-plane" || n["internalIp"] != "192.168.1.10" || n["status"] != "set-up" || n["removing"] != false ||
		n["createdAt"] != "2026-12-02T07:00:00Z" {
		t.Errorf("node = %v", n)
	}
	// An unset internal IP is left out rather than sent as an empty string
	if w := got.Items[1].Node; w["status"] != "rolling-back" || w["removing"] != true || w["internalIp"] != nil {
		t.Errorf("worker = %v", w)
	}

	// What Velrod read of each: the control plane read, with its latest reading and its unfinished Pods
	c := got.Items[0]
	if !c.Health.Collected || !c.Health.ReadAt.Equal(read) || c.Health.Kubernetes.KubeletVersion != "v1.37.4" || c.Latest == nil ||
		!c.Latest.Time.Equal(read) || *c.Latest.CPUCores != 0.25 || *c.Latest.MemoryWorkingSet != 1<<30 || c.Pods == nil || *c.Pods != 1 {
		t.Errorf("control plane's summary %+v", c)
	}
	// The worker being removed isn't read, and runs none of the cluster's Pods; a cluster never read has no Pod counts
	if w := got.Items[1]; w.Health.Collected || w.Latest != nil || w.Pods == nil || *w.Pods != 1 {
		t.Errorf("worker's summary %+v", w)
	}
	if s := got.Items[2]; s.Health.Collected || s.Latest != nil || s.Pods != nil {
		t.Errorf("staging's node %+v", s)
	}
	if len(m.latestOf) != 3 {
		t.Errorf("latest samples asked of %v, want every node", m.latestOf)
	}
}

func TestListNodesEmptyIsAnArray(t *testing.T) {
	rec := do(t, handler(Stores{}), http.MethodGet, "/api/v1/nodes", "")

	if body := strings.TrimSpace(rec.Body.String()); body != `{"items":[]}` {
		t.Fatalf("body = %s, want {\"items\":[]}", body)
	}
}
