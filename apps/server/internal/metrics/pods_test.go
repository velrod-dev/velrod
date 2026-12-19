package metrics

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
)

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestStorePodHistory(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	cp, worker := newNodes(t, pool)
	ctx := t.Context()
	var clusterID uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT cluster_id FROM nodes WHERE id = $1`, cp).Scan(&clusterID); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 15, 12, 0, 30, 0, time.UTC)

	// For the last 2 days, a minute apart: CoreDNS's two Pods, one on each node, and a static Pod on the control plane
	var samples []podSample
	for at := now.Truncate(time.Minute).Add(-48 * time.Hour); !at.After(now); at = at.Add(time.Minute) {
		samples = append(samples,
			podSample{nodeID: cp, at: at, namespace: "kube-system", name: "coredns-a", workloadKind: "Deployment", workloadName: "coredns", cpuCores: ptr(0.25), memory: ptr[int64](20 << 20)},
			podSample{nodeID: worker, at: at, namespace: "kube-system", name: "coredns-b", workloadKind: "Deployment", workloadName: "coredns", cpuCores: ptr(0.5), memory: ptr[int64](30 << 20)},
			podSample{nodeID: cp, at: at, namespace: "kube-system", name: "etcd-cp-1", cpuCores: ptr(1.0)})
	}
	if err := store.writePods(ctx, samples); err != nil {
		t.Fatal(err)
	}

	// Over the last hour, a point a minute for each Pod on the node
	bounds, pods, err := store.PodSeries(ctx, cp, RangeHour, now)
	if err != nil {
		t.Fatal(err)
	}
	// Velrod has read the Pods for longer, so the series covers the hour
	if bounds.Step != time.Minute || !bounds.To.Equal(time.Date(2026, 12, 15, 12, 1, 0, 0, time.UTC)) || !bounds.From.Equal(bounds.To.Add(-time.Hour)) || len(pods) != 2 ||
		pods[0].Key.Name != "coredns-a" || len(pods[0].Points) != 60 || *pods[0].Points[59].CPUCores != 0.25 || *pods[0].Points[59].Memory != 20<<20 ||
		pods[1].Key.Name != "etcd-cp-1" || pods[1].Points[0].Memory != nil {
		t.Fatalf("bounds %+v, pods %+v", bounds, pods)
	}

	// A workload's Pods together, wherever they ran; a Pod of its own is no workload
	workloadBounds, workloads, err := store.WorkloadSeries(ctx, clusterID, Range6h, now)
	if err != nil {
		t.Fatal(err)
	}
	if !workloadBounds.From.Equal(workloadBounds.To.Add(-6*time.Hour)) || len(workloads) != 1 || workloads[0].Key.Kind != "Deployment" || workloads[0].Key.Name != "coredns" || len(workloads[0].Points) != 180 {
		t.Fatalf("workloads %+v", workloads)
	}
	if last := workloads[0].Points[179]; *last.CPUCores != 0.75 || *last.Memory != 50<<20 {
		t.Errorf("coredns, last 2 minutes: %v cores, %v bytes", *last.CPUCores, *last.Memory)
	}

	// Over 7 days, from the 5-minute averages, which go back 24 hours of samples
	if err := store.averagePods(ctx, now); err != nil {
		t.Fatal(err)
	}
	week, pods, err := store.PodSeries(ctx, worker, RangeWeek, now)
	if err != nil {
		t.Fatal(err)
	}
	// Averages from 24 hours ago are the first the week has, so its series starts there
	if len(pods) != 1 || len(pods[0].Points) != 48 || *pods[0].Points[0].CPUCores != 0.5 || !week.From.Equal(pods[0].Points[0].At) {
		t.Errorf("7 days from %v: %+v", week.From, pods)
	}

	// Days of samples go once all of them are older than 24 hours, and averages after 7 days
	if _, err := pool.Exec(ctx, `INSERT INTO pod_samples_5m (node_id, bucket, namespace, name, workload_kind, workload_name, cpu_cores)
		VALUES ($1, $2, 'default', 'old', '', '', 1)`, cp, now.Add(-8*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := store.dropOld(ctx, now); err != nil {
		t.Fatal(err)
	}
	rows, _ := pool.Query(ctx, `SELECT c.relname FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
		WHERE i.inhparent = 'pod_samples'::regclass ORDER BY 1`)
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	// The 13th ended more than 24 hours ago; the 16th was made ahead of midnight
	if err != nil || len(names) != 3 || names[0] != "pod_samples_p20261214" || names[2] != "pod_samples_p20261216" {
		t.Errorf("partitions %v, %v", names, err)
	}
	var old int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM pod_samples_5m WHERE bucket < $1`, now.Add(-PodAverageRetention)).Scan(&old); err != nil || old != 0 {
		t.Errorf("%d averages older than 7 days, %v", old, err)
	}
	if _, _, err := store.PodSeries(ctx, cp, "2h", now); err != ErrUnknownRange {
		t.Errorf("unknown range: %v", err)
	}
}

// A Pod whose owner changed within 5 minutes, as when a ReplicaSet adopts it, averages under the latest, rather than
// failing the averaging for good.
func TestStoreAveragesAPodThatChangedOwner(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	cp, _ := newNodes(t, pool)
	ctx := t.Context()
	now := time.Date(2026, 12, 15, 12, 10, 0, 0, time.UTC)
	at := now.Add(-10 * time.Minute)
	samples := []podSample{
		{nodeID: cp, at: at, namespace: "default", name: "web-1", cpuCores: ptr(0.25)},
		{nodeID: cp, at: at.Add(time.Minute), namespace: "default", name: "web-1", workloadKind: "Deployment", workloadName: "web", cpuCores: ptr(0.75)},
	}
	if err := store.writePods(ctx, samples); err != nil {
		t.Fatal(err)
	}
	if err := store.averagePods(ctx, now); err != nil {
		t.Fatal(err)
	}
	var kind, name string
	var cpu float64
	if err := pool.QueryRow(ctx, `SELECT workload_kind, workload_name, cpu_cores FROM pod_samples_5m WHERE name = 'web-1'`).Scan(&kind, &name, &cpu); err != nil {
		t.Fatal(err)
	}
	if kind != "Deployment" || name != "web" || cpu != 0.5 {
		t.Errorf("average %s %s %v", kind, name, cpu)
	}
}
