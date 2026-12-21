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
			podSample{nodeID: cp, at: at, namespace: "kube-system", name: "coredns-a", workloadKind: "Deployment", workloadName: "coredns", cpuCores: ptr(0.25), memory: ptr[int64](20 << 20),
				received: ptr(1000.0), transmitted: ptr(4000.0), disk: ptr[int64](1 << 20)},
			podSample{nodeID: worker, at: at, namespace: "kube-system", name: "coredns-b", workloadKind: "Deployment", workloadName: "coredns", cpuCores: ptr(0.5), memory: ptr[int64](30 << 20),
				received: ptr(500.0), transmitted: ptr(2000.0), disk: ptr[int64](3 << 20)},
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
	if last := workloads[0].Points[179]; *last.CPUCores != 0.75 || *last.Memory != 50<<20 ||
		*last.NetworkReceive != 1500 || *last.NetworkTransmit != 6000 || *last.Disk != 4<<20 {
		t.Errorf("coredns, last 2 minutes: %v cores, %v bytes, %v and %v bytes/s, %v on disk",
			*last.CPUCores, *last.Memory, *last.NetworkReceive, *last.NetworkTransmit, *last.Disk)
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
	if len(pods) != 1 || len(pods[0].Points) != 48 || *pods[0].Points[0].CPUCores != 0.5 || !week.From.Equal(pods[0].Points[0].At) ||
		*pods[0].Points[0].NetworkTransmit != 2000 || *pods[0].Points[0].Disk != 3<<20 {
		t.Errorf("7 days from %v: %+v", week.From, pods)
	}

	// Over 30 days, from 2-hour averages of the 5-minute ones, with one from 20 days ago that only they still hold,
	// where the series starts
	if _, err := pool.Exec(ctx, `INSERT INTO pod_samples_2h (node_id, bucket, namespace, name, workload_kind, workload_name, cpu_cores)
		VALUES ($1, $2, 'kube-system', 'coredns-b', 'Deployment', 'coredns', 0.5)`, worker, now.Add(-20*24*time.Hour).Truncate(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	month, pods, err := store.PodSeries(ctx, worker, RangeMonth, now)
	if err != nil {
		t.Fatal(err)
	}
	if month.Range != RangeMonth || month.Step != 2*time.Hour || len(pods) != 1 || len(pods[0].Points) != 13 || !month.From.Equal(pods[0].Points[0].At) ||
		*pods[0].Points[12].CPUCores != 0.5 || *pods[0].Points[12].Memory != 30<<20 {
		t.Errorf("30 days from %v, step %v: %+v", month.From, month.Step, pods)
	}
	_, workloads, err = store.WorkloadSeries(ctx, clusterID, RangeMonth, now)
	if err != nil {
		t.Fatal(err)
	}
	// 20 days ago, coredns had only the one Pod Velrod still has an average of
	if len(workloads) != 1 || len(workloads[0].Points) != 13 || *workloads[0].Points[0].CPUCores != 0.5 || *workloads[0].Points[12].CPUCores != 0.75 {
		t.Errorf("workloads over 30 days: %+v", workloads)
	}

	// Days of samples go once all of them are older than 24 hours, 5-minute averages after 7 days, and 2-hour ones
	// after 30
	for table, age := range map[string]time.Duration{"pod_samples_5m": 8 * 24 * time.Hour, "pod_samples_2h": 31 * 24 * time.Hour} {
		if _, err := pool.Exec(ctx, `INSERT INTO `+table+` (node_id, bucket, namespace, name, workload_kind, workload_name, cpu_cores)
			VALUES ($1, $2, 'default', 'old', '', '', 1)`, cp, now.Add(-age)); err != nil {
			t.Fatal(err)
		}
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
	var old5m, old2h, kept int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM pod_samples_5m WHERE bucket < $1), (SELECT count(*) FROM pod_samples_2h WHERE bucket < $2),
		(SELECT count(*) FROM pod_samples_2h WHERE bucket < $1)`, now.Add(-PodAverageRetention), now.Add(-PodLongAverageRetention)).Scan(&old5m, &old2h, &kept); err != nil ||
		old5m != 0 || old2h != 0 || kept != 1 {
		t.Errorf("5-minute averages older than 7 days %d, 2-hour ones older than 30 days %d, and older than 7 %d, %v", old5m, old2h, kept, err)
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

// The 2 hours under way have an average of their 5-minute averages so far, which each run averages again.
func TestStoreAveragesTheTwoHoursUnderWay(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	cp, _ := newNodes(t, pool)
	ctx := t.Context()
	start := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	write := func(at time.Time, cpu float64) {
		sample := podSample{nodeID: cp, at: at, namespace: "default", name: "web-1", workloadKind: "Deployment", workloadName: "web", cpuCores: ptr(cpu)}
		if err := store.writePods(ctx, []podSample{sample}); err != nil {
			t.Fatal(err)
		}
	}
	average := func(now time.Time) (cpu float64, rows int) {
		if err := store.averagePods(ctx, now); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `SELECT cpu_cores, (SELECT count(*) FROM pod_samples_2h) FROM pod_samples_2h WHERE bucket = $1`, start).Scan(&cpu, &rows); err != nil {
			t.Fatal(err)
		}
		return cpu, rows
	}

	write(start.Add(time.Minute), 0.25)
	if cpu, rows := average(start.Add(10 * time.Minute)); cpu != 0.25 || rows != 1 {
		t.Errorf("after 10 minutes: %v cores, %d rows", cpu, rows)
	}
	write(start.Add(31*time.Minute), 0.75)
	if cpu, rows := average(start.Add(40 * time.Minute)); cpu != 0.5 || rows != 1 {
		t.Errorf("after 40 minutes: %v cores, %d rows", cpu, rows)
	}
}
