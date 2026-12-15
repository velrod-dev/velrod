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
	// asked is the range Series was last asked for
	asked metrics.Range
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
	read := time.Date(2026, 12, 14, 20, 0, 0, 0, time.UTC)
	booted := time.Date(2026, 12, 14, 3, 38, 52, 0, time.UTC)
	m := &fakeMetrics{health: metrics.Health{ReadAt: read, KubernetesReadAt: read, Kubernetes: &metrics.KubernetesNode{
		KubeletVersion: "v1.37.4", Capacity: metrics.Resources{CPUCores: 2, Memory: 4 << 30, Pods: 110},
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
		k.KubeletVersion != "v1.37.4" || k.Capacity.Memory != 4<<30 || k.Conditions[0].Status != True || *k.Conditions[0].Message != "kubelet is posting ready status" {
		t.Errorf("health %+v, node %+v", got, k)
	}
	// A filesystem without inodes says nothing of them, rather than that it has none
	if fs := *got.Filesystems; got.BootedAt == nil || !got.BootedAt.Equal(booted) || len(fs) != 2 || *fs[0].Inodes != 1302528 ||
		*fs[0].InodesUsed != 33158 || fs[1].Path != "/boot/efi" || fs[1].Inodes != nil || fs[1].InodesUsed != nil {
		t.Errorf("booted %v, filesystems %+v", got.BootedAt, fs)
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
	n := nodes.Node{ID: uuid.New(), ClusterID: uuid.New(), Role: nodes.RoleWorker, Name: "worker-1"}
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
	n := nodes.Node{ID: uuid.New(), ClusterID: uuid.New(), Role: nodes.RoleWorker, Name: "worker-1"}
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
