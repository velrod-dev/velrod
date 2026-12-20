package api

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/metrics"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
)

type fakeMetrics struct {
	health metrics.Health
	series metrics.Series
	// asked is the range Series or ClusterSeries was last asked for
	asked metrics.Range
	state metrics.ClusterState
	// states, when set, are each cluster's state, in place of state for every one
	states    map[uuid.UUID]metrics.ClusterState
	nodes     []metrics.NodeSeries
	pods      []metrics.PodSeries
	workloads []metrics.WorkloadSeries
	// nodesHealth is each node's health, as NodesHealth gives it; totals are what Totals gives, and totalsOf the nodes it
	// was last asked for
	nodesHealth map[uuid.UUID]metrics.Health
	totals      []metrics.UsagePoint
	totalsOf    []uuid.UUID
	// latest are each node's latest samples, as LatestSamples gives them, and latestOf the nodes it was last asked for
	latest   map[uuid.UUID]metrics.Sample
	latestOf []uuid.UUID
}

func (f *fakeMetrics) LatestSamples(_ context.Context, nodeIDs []uuid.UUID, _ time.Time) (map[uuid.UUID]metrics.Sample, error) {
	f.latestOf = nodeIDs
	return f.latest, nil
}

func (f *fakeMetrics) NodesHealth(context.Context, []uuid.UUID) (map[uuid.UUID]metrics.Health, error) {
	return f.nodesHealth, nil
}

func (f *fakeMetrics) Totals(_ context.Context, nodeIDs []uuid.UUID, r metrics.Range, _ time.Time) (metrics.Series, []metrics.UsagePoint, error) {
	f.asked, f.totalsOf = r, nodeIDs
	return f.series, f.totals, nil
}

func (f *fakeMetrics) PodSeries(_ context.Context, _ uuid.UUID, r metrics.Range, _ time.Time) (metrics.Series, []metrics.PodSeries, error) {
	f.asked = r
	return f.series, f.pods, nil
}

func (f *fakeMetrics) WorkloadSeries(_ context.Context, _ uuid.UUID, r metrics.Range, _ time.Time) (metrics.Series, []metrics.WorkloadSeries, error) {
	f.asked = r
	return f.series, f.workloads, nil
}

func (f *fakeMetrics) ClusterState(_ context.Context, id uuid.UUID) (metrics.ClusterState, error) {
	if f.states != nil {
		return f.states[id], nil
	}
	return f.state, nil
}

func (f *fakeMetrics) ClusterStates(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]metrics.ClusterState, error) {
	states := make(map[uuid.UUID]metrics.ClusterState, len(ids))
	for _, id := range ids {
		states[id], _ = f.ClusterState(ctx, id)
	}
	return states, nil
}

func (f *fakeMetrics) ClusterSeries(_ context.Context, _ uuid.UUID, r metrics.Range, _ time.Time) (metrics.Series, []metrics.NodeSeries, error) {
	f.asked = r
	return f.series, f.nodes, nil
}

func (f *fakeMetrics) Health(context.Context, uuid.UUID) (metrics.Health, error) {
	return f.health, nil
}

func (f *fakeMetrics) Series(_ context.Context, _ uuid.UUID, r metrics.Range, _ time.Time) (metrics.Series, error) {
	f.asked = r
	return f.series, nil
}

// clusterOf is a cluster that's set up, as a connected one is, holding n.
func clusterOf(n nodes.Node) *fakeClusters {
	return &fakeClusters{list: []clusters.Cluster{{ID: n.ClusterID, Name: "prod", SetUp: true, Nodes: []nodes.Node{n}}}}
}

func TestGetNodeHealth(t *testing.T) {
	n := nodes.Node{ID: uuid.New(), ClusterID: uuid.New(), Role: nodes.RoleWorker, Name: "worker-1", Status: nodes.StatusSetUp}
	// Read just now, as the handler's clock has it
	read := time.Now().UTC().Truncate(time.Second)
	booted := time.Date(2026, 12, 14, 3, 38, 52, 0, time.UTC)
	m := &fakeMetrics{health: metrics.Health{ReadAt: read, KubernetesReadAt: read, Kubernetes: &metrics.KubernetesNode{
		KubeletVersion: "v1.37.4", Capacity: metrics.Resources{CPUCores: 2, Memory: 4 << 30, Pods: 110}, UserNamespaces: true,
		Conditions: []metrics.Condition{{Type: "Ready", Status: "True", Reason: "KubeletReady", Message: "kubelet is posting ready status\n", Since: read}},
	}, BootedAt: booted, Filesystems: []metrics.Filesystem{
		{Path: "/", Device: "/dev/vda1", Type: "ext4", Size: 20922114048, Used: 2058289152, Inodes: 1302528, InodesUsed: 33158},
		{Path: "/boot/efi", Device: "/dev/vda15", Type: "vfat", Size: 129718272, Used: 9322496},
	}}}
	h := handler(Stores{Nodes: &fakeNodes{list: []nodes.Node{n}}, Clusters: clusterOf(n), Metrics: m})

	rec := do(t, h, http.MethodGet, "/api/v1/nodes/"+n.ID.String()+"/health", "")
	var got NodeHealth
	if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("status %d, %v: %s", rec.Code, err, rec.Body)
	}
	k := got.Kubernetes
	if !got.Collected || got.ReadAt == nil || !got.ReadAt.Equal(read) || got.Problem != nil || got.ProblemSince != nil || k == nil ||
		k.KubeletVersion != "v1.37.4" || k.Capacity.Memory != 4<<30 || !k.UserNamespaces || k.Conditions[0].Status != True ||
		*k.Conditions[0].Message != "kubelet is posting ready status" {
		t.Errorf("health %+v, node %+v", got, k)
	}
	// A filesystem without inodes says nothing of them, rather than that it has none
	if fs := *got.Filesystems; got.BootedAt == nil || !got.BootedAt.Equal(booted) || len(fs) != 2 || *fs[0].Inodes != 1302528 ||
		*fs[0].InodesUsed != 33158 || fs[1].Path != "/boot/efi" || fs[1].Inodes != nil || fs[1].InodesUsed != nil {
		t.Errorf("booted %v, filesystems %+v", got.BootedAt, fs)
	}

	// A read longer ago than a few reads is out of date, as when the worker stopped
	m.health.ReadAt = read.Add(-time.Minute)
	rec = do(t, h, http.MethodGet, "/api/v1/nodes/"+n.ID.String()+"/health", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Problem == nil ||
		*got.Problem != "Velrod reads it every 15 seconds, but hasn't lately: its worker may have stopped." {
		t.Errorf("overdue: %+v", got)
	}

	// A node Velrod never read, in a cluster it doesn't read, has nothing to say
	m.health = metrics.Health{}
	h = handler(Stores{Nodes: &fakeNodes{list: []nodes.Node{n}}, Clusters: &fakeClusters{list: []clusters.Cluster{{ID: n.ClusterID}}}, Metrics: m})
	rec = do(t, h, http.MethodGet, "/api/v1/nodes/"+n.ID.String()+"/health", "")
	if body := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusOK || body != `{"collected":false}` {
		t.Errorf("status %d, body %s", rec.Code, body)
	}

	rec = do(t, h, http.MethodGet, "/api/v1/nodes/"+uuid.NewString()+"/health", "")
	if p := decodeProblem(t, rec); rec.Code != http.StatusNotFound || p.Title != "Node not found" {
		t.Errorf("unknown node: %d %+v", rec.Code, p)
	}
}

func TestGetNodeMetrics(t *testing.T) {
	n := nodes.Node{ID: uuid.New(), ClusterID: uuid.New(), Role: nodes.RoleWorker, Status: nodes.StatusSetUp, Name: "worker-1"}
	from := time.Date(2026, 12, 14, 19, 0, 0, 0, time.UTC)
	cpu, peak, memory, io := 0.25, 0.5, int64(1<<30), 0.01
	m := &fakeMetrics{series: metrics.Series{Range: metrics.RangeDay, Step: 5 * time.Minute, From: from, To: from.Add(24 * time.Hour),
		Points: []metrics.Point{{Sample: metrics.Sample{At: from, CPUCores: &cpu, MemoryWorkingSet: &memory, IOPressure: &io}, CPUCoresPeak: &peak}}}}
	h := handler(Stores{Nodes: &fakeNodes{list: []nodes.Node{n}}, Metrics: m})

	rec := do(t, h, http.MethodGet, "/api/v1/nodes/"+n.ID.String()+"/metrics?range=24h", "")
	var got NodeMetrics
	if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("status %d, %v: %s", rec.Code, err, rec.Body)
	}
	p := got.Points[0]
	if m.asked != metrics.RangeDay || got.Range != N24H || got.Step != 300 || !got.From.Equal(from) || len(got.Points) != 1 ||
		*p.CPUCores != 0.25 || *p.CPUCoresPeak != 0.5 || *p.MemoryWorkingSet != 1<<30 || *p.IoPressure != 0.01 || p.NetworkReceive != nil {
		t.Errorf("metrics %+v, point %+v", got, p)
	}
	// Absent fields stay out of the JSON, rather than read as zero
	if strings.Contains(rec.Body.String(), "networkReceive") {
		t.Errorf("body %s", rec.Body)
	}

	do(t, h, http.MethodGet, "/api/v1/nodes/"+n.ID.String()+"/metrics", "")
	if m.asked != metrics.RangeHour {
		t.Errorf("the default range is %q", m.asked)
	}
	rec = do(t, h, http.MethodGet, "/api/v1/nodes/"+n.ID.String()+"/metrics?range=2h", "")
	if p := decodeProblem(t, rec); rec.Code != http.StatusBadRequest || p.Title != "Unknown range" {
		t.Errorf("unknown range: %d %+v", rec.Code, p)
	}
	rec = do(t, h, http.MethodGet, "/api/v1/nodes/"+uuid.NewString()+"/metrics", "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown node: %d", rec.Code)
	}
}

// Every field of a sample the store reads reaches the API, as do the peaks.
func TestNodeMetricsCarryEveryField(t *testing.T) {
	n := nodes.Node{ID: uuid.New(), ClusterID: uuid.New(), Role: nodes.RoleWorker, Status: nodes.StatusSetUp, Name: "worker-1"}
	p := metrics.Point{CPUCoresPeak: new(float64), MemoryWorkingSetPeak: new(int64)}
	fields := 2
	sample := reflect.ValueOf(&p.Sample).Elem()
	for i := range sample.NumField() {
		if f := sample.Field(i); f.Kind() == reflect.Pointer {
			f.Set(reflect.New(f.Type().Elem()))
			fields++
		}
	}
	h := handler(Stores{Nodes: &fakeNodes{list: []nodes.Node{n}}, Metrics: &fakeMetrics{series: metrics.Series{Points: []metrics.Point{p}}}})
	rec := do(t, h, http.MethodGet, "/api/v1/nodes/"+n.ID.String()+"/metrics", "")
	var got struct{ Points []map[string]any }
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got.Points) != 1 {
		t.Fatalf("%v: %s", err, rec.Body)
	}
	// Besides the time
	if len(got.Points[0]) != fields+1 {
		t.Errorf("the point has %d fields, want %d of the sample's and peaks, and the time: %v", len(got.Points[0]), fields+1, got.Points[0])
	}
}

// Every range the contract offers is one the store serves.
func TestMetricsRangesMatchTheContract(t *testing.T) {
	ranges := metrics.Ranges()
	contract := []MetricsRange{N1H, N6H, N24H, N7D, N30D}
	if len(ranges) != len(contract) {
		t.Fatalf("store ranges %v, contract %v", ranges, contract)
	}
	for i, r := range contract {
		if string(r) != string(ranges[i]) {
			t.Errorf("range %d: contract %q, store %q", i, r, ranges[i])
		}
	}
}

// labState is the lab's cluster as Velrod last read it: one Deployment, a Pod on each node and a warning.
func labState(read time.Time) metrics.ClusterState {
	cpu, memory := 0.002, int64(19<<20)
	return metrics.ClusterState{ReadAt: read, Snapshot: &metrics.Snapshot{Nodes: 2, NodesReady: 1,
		ControlPlane: metrics.ControlPlane{Ready: true, FailedChecks: []string{}, Components: []metrics.Component{{Name: "etcd", Node: "cp-1", Ready: true}}},
		Workloads:    []metrics.Workload{{Kind: "Deployment", Namespace: "kube-system", Name: "coredns", Desired: 2, Ready: 1, Pods: 2, Restarts: 3, CPUCores: &cpu}},
		Pods: []metrics.Pod{
			{Namespace: "kube-system", Name: "coredns-1", Node: "cp-1", WorkloadKind: "Deployment", WorkloadName: "coredns", Phase: "Running", Ready: true,
				Containers: 1, ReadyContainers: 1, StartedAt: read.Add(-time.Hour), CPUCores: &cpu, Memory: &memory},
			{Namespace: "kube-system", Name: "coredns-2", Node: "worker-1", WorkloadKind: "Deployment", WorkloadName: "coredns", Phase: "Running",
				Containers: 1, Restarts: 3, Reason: "CrashLoopBackOff"},
		},
		Events: []metrics.Event{{At: read.Add(-time.Minute), Count: 3, Namespace: "kube-system", Kind: "Pod", Name: "coredns-2", Reason: "BackOff",
			Message: "Back-off restarting failed container"}},
	}}
}

func TestGetClusterState(t *testing.T) {
	cp := nodes.Node{ID: uuid.New(), ClusterID: uuid.New(), Role: nodes.RoleControlPlane, Status: nodes.StatusSetUp, Name: "cp-1"}
	read := time.Now().UTC().Truncate(time.Second)
	m := &fakeMetrics{state: labState(read)}
	h := handler(Stores{Clusters: clusterOf(cp), Metrics: m})

	rec := do(t, h, http.MethodGet, "/api/v1/clusters/"+cp.ClusterID.String()+"/state", "")
	var got ClusterState
	if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("status %d, %v: %s", rec.Code, err, rec.Body)
	}
	w, e := (*got.Workloads)[0], (*got.Events)[0]
	if !got.Collected || !got.ReadAt.Equal(read) || got.Problem != nil || *got.Nodes != 2 || *got.NodesReady != 1 || !got.ControlPlane.Ready ||
		got.ControlPlane.Components[0].Name != "etcd" || w.Kind != Deployment || w.Ready != 1 || *w.CPUCores != 0.002 || w.Memory != nil ||
		e.Reason != "BackOff" || e.Count != 3 || *e.Namespace != "kube-system" {
		t.Errorf("state %+v", got)
	}
	// Pods are each node's to list
	if strings.Contains(rec.Body.String(), "coredns-1") {
		t.Errorf("body %s", rec.Body)
	}

	// It reads a cluster once a minute, so a read 4 minutes ago is out of date
	m.state = labState(read.Add(-4 * time.Minute))
	rec = do(t, h, http.MethodGet, "/api/v1/clusters/"+cp.ClusterID.String()+"/state", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Problem == nil ||
		*got.Problem != "Velrod reads it every minute, but hasn't lately: its worker may have stopped." {
		t.Errorf("overdue: %+v", got)
	}

	// A cluster Velrod never read, and doesn't read, has nothing to say
	m.state = metrics.ClusterState{}
	h = handler(Stores{Clusters: &fakeClusters{list: []clusters.Cluster{{ID: cp.ClusterID}}}, Metrics: m})
	rec = do(t, h, http.MethodGet, "/api/v1/clusters/"+cp.ClusterID.String()+"/state", "")
	if body := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusOK || body != `{"collected":false}` {
		t.Errorf("status %d, body %s", rec.Code, body)
	}
	rec = do(t, h, http.MethodGet, "/api/v1/clusters/"+uuid.NewString()+"/state", "")
	if p := decodeProblem(t, rec); rec.Code != http.StatusNotFound || p.Title != "Cluster not found" {
		t.Errorf("unknown cluster: %d %+v", rec.Code, p)
	}
}

func TestGetNodePods(t *testing.T) {
	worker := nodes.Node{ID: uuid.New(), ClusterID: uuid.New(), Role: nodes.RoleWorker, Status: nodes.StatusSetUp, Name: "worker-1"}
	read := time.Date(2026, 12, 15, 13, 14, 0, 0, time.UTC)
	cpu := 0.004
	m := &fakeMetrics{state: labState(read), series: metrics.Series{Range: metrics.Range6h, Step: 2 * time.Minute, From: read.Add(-6 * time.Hour), To: read},
		pods: []metrics.PodSeries{{Key: metrics.PodKey{Namespace: "kube-system", Name: "coredns-2"}, Points: []metrics.UsagePoint{{At: read.Add(-time.Hour), CPUCores: &cpu}}}}}
	h := handler(Stores{Nodes: &fakeNodes{list: []nodes.Node{worker}}, Metrics: m})

	rec := do(t, h, http.MethodGet, "/api/v1/nodes/"+worker.ID.String()+"/pods?range=6h", "")
	var got NodePods
	if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("status %d, %v: %s", rec.Code, err, rec.Body)
	}
	if !got.ReadAt.Equal(read) || len(got.Pods) != 1 {
		t.Fatalf("pods %+v", got)
	}
	if p := got.Pods[0]; p.Name != "coredns-2" || *p.WorkloadName != "coredns" || p.Ready || *p.Reason != "CrashLoopBackOff" || p.Restarts != 3 ||
		p.CPUCores != nil || p.StartedAt != nil || len(p.Points) != 1 || *p.Points[0].CPUCores != 0.004 {
		t.Errorf("pod %+v", p)
	}
	if m.asked != metrics.Range6h || got.Range != N6H || got.Step != 120 {
		t.Errorf("asked %q, range %q, step %d", m.asked, got.Range, got.Step)
	}

	// Before Velrod reads the cluster, a node has no Pods to list
	h = handler(Stores{Nodes: &fakeNodes{list: []nodes.Node{worker}}, Metrics: &fakeMetrics{}})
	rec = do(t, h, http.MethodGet, "/api/v1/nodes/"+worker.ID.String()+"/pods", "")
	var none NodePods
	if err := json.Unmarshal(rec.Body.Bytes(), &none); rec.Code != http.StatusOK || err != nil || none.ReadAt != nil || len(none.Pods) != 0 {
		t.Errorf("status %d, body %s", rec.Code, rec.Body)
	}
	rec = do(t, h, http.MethodGet, "/api/v1/nodes/"+worker.ID.String()+"/pods?range=2h", "")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("unknown range: %d", rec.Code)
	}
}

func TestGetWorkloadMetrics(t *testing.T) {
	cp := nodes.Node{ID: uuid.New(), ClusterID: uuid.New(), Role: nodes.RoleControlPlane, Status: nodes.StatusSetUp, Name: "cp-1"}
	from := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	cpu := 0.75
	m := &fakeMetrics{series: metrics.Series{Range: metrics.RangeHour, Step: time.Minute, From: from, To: from.Add(time.Hour)},
		workloads: []metrics.WorkloadSeries{
			{Key: metrics.WorkloadKey{Kind: "Job", Namespace: "default", Name: "backup-29340000"}, Points: []metrics.UsagePoint{{At: from, CPUCores: &cpu}}},
			{Key: metrics.WorkloadKey{Kind: "Deployment", Namespace: "kube-system", Name: "coredns"}, Points: []metrics.UsagePoint{{At: from, CPUCores: &cpu}}},
		}}
	h := handler(Stores{Clusters: clusterOf(cp), Metrics: m})

	rec := do(t, h, http.MethodGet, "/api/v1/clusters/"+cp.ClusterID.String()+"/workloads/metrics", "")
	var got WorkloadMetrics
	if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("status %d, %v: %s", rec.Code, err, rec.Body)
	}
	// A Job's Pods aren't a workload Velrod lists
	if m.asked != metrics.RangeHour || got.Step != 60 || len(got.Workloads) != 1 || got.Workloads[0].Kind != Deployment || *got.Workloads[0].Points[0].CPUCores != 0.75 {
		t.Errorf("metrics %+v", got)
	}
	rec = do(t, h, http.MethodGet, "/api/v1/clusters/"+uuid.NewString()+"/workloads/metrics", "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown cluster: %d", rec.Code)
	}
}

func TestGetClusterMetrics(t *testing.T) {
	cp := nodes.Node{ID: uuid.New(), ClusterID: uuid.New(), Role: nodes.RoleControlPlane, Status: nodes.StatusSetUp, Name: "cp-1"}
	worker := nodes.Node{ID: uuid.New(), ClusterID: cp.ClusterID, Role: nodes.RoleWorker, Status: nodes.StatusSetUp, Name: "worker-1"}
	from := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	cpu := 0.5
	m := &fakeMetrics{series: metrics.Series{Range: metrics.Range6h, Step: time.Minute, From: from, To: from.Add(6 * time.Hour)},
		nodes:       []metrics.NodeSeries{{Key: worker.ID, Points: []metrics.Point{{Sample: metrics.Sample{At: from, CPUCores: &cpu}}}}},
		nodesHealth: map[uuid.UUID]metrics.Health{worker.ID: {Kubernetes: &metrics.KubernetesNode{Capacity: metrics.Resources{CPUCores: 2, Memory: 4 << 30}}}}}
	cl := &fakeClusters{list: []clusters.Cluster{{ID: cp.ClusterID, SetUp: true, Nodes: []nodes.Node{cp, worker}}}}
	h := handler(Stores{Clusters: cl, Metrics: m})

	rec := do(t, h, http.MethodGet, "/api/v1/clusters/"+cp.ClusterID.String()+"/metrics?range=6h", "")
	var got ClusterMetrics
	if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("status %d, %v: %s", rec.Code, err, rec.Body)
	}
	// Every node, as the cluster lists them, one with no samples yet
	if m.asked != metrics.Range6h || got.Step != 60 || len(got.Nodes) != 2 || got.Nodes[0].NodeID != cp.ID || len(got.Nodes[0].Points) != 0 ||
		got.Nodes[1].NodeID != worker.ID || *got.Nodes[1].Points[0].CPUCores != 0.5 || got.Nodes[1].Points[0].MemoryWorkingSet != nil {
		t.Errorf("metrics %+v", got)
	}
	// With the capacity its Node gives
	if n := got.Nodes[1]; *n.CPUCapacity != 2 || *n.MemoryCapacity != 4<<30 {
		t.Errorf("node %+v", n)
	}
	rec = do(t, h, http.MethodGet, "/api/v1/clusters/"+cp.ClusterID.String()+"/metrics?range=2h", "")
	if p := decodeProblem(t, rec); rec.Code != http.StatusBadRequest || p.Title != "Unknown range" {
		t.Errorf("unknown range: %d %+v", rec.Code, p)
	}
}
