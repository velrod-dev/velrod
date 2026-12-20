package metrics

import (
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
)

// newNodes stores a cluster of two nodes, and returns their IDs.
func newNodes(t *testing.T, pool *pgxpool.Pool) (uuid.UUID, uuid.UUID) {
	t.Helper()
	c, err := clusters.NewStore(pool).Create(t.Context(), clusters.New{Name: "lab", KubernetesVersion: "1.37", ContainerRuntime: clusters.RuntimeContainerd,
		CNI: clusters.CNIFlannel, PodNetworkCIDR: "10.244.0.0/16", ServiceCIDR: "10.96.0.0/12", DNSDomain: "cluster.local",
		Nodes: []nodes.New{
			{Role: nodes.RoleControlPlane, Name: "cp-1", Address: "10.0.0.1", SSHPort: 22, SSHUser: "root"},
			{Role: nodes.RoleWorker, Name: "worker-1", Address: "10.0.0.2", SSHPort: 22, SSHUser: "root"},
		}})
	if err != nil {
		t.Fatal(err)
	}
	return c.Nodes[0].ID, c.Nodes[1].ID
}

func ptr[T any](v T) *T { return &v }

func partitions(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, _ := pool.Query(t.Context(), `SELECT c.relname FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
		WHERE i.inhparent = 'node_samples'::regclass ORDER BY 1`)
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return names
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestStoreWritesSamplesIntoTheirDaysPartitions(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	cp, worker := newNodes(t, pool)
	at := time.Date(2026, 12, 14, 23, 59, 45, 0, time.UTC)

	samples := []Sample{{NodeID: cp, At: at, CPUCores: ptr(0.5), MemoryWorkingSet: ptr[int64](1 << 30)}, {NodeID: worker, At: at}}
	if err := store.write(t.Context(), samples, nil); err != nil {
		t.Fatal(err)
	}
	// Each day's partition, and the next day's, ready for midnight
	if got := partitions(t, pool); len(got) != 2 || got[0] != "node_samples_p20261214" || got[1] != "node_samples_p20261215" {
		t.Errorf("partitions %v", got)
	}
	if err := store.write(t.Context(), []Sample{{NodeID: cp, At: at.Add(Interval)}}, nil); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM node_samples_p20261215`).Scan(&count); err != nil || count != 1 {
		t.Errorf("%d samples after midnight, %v", count, err)
	}

	// A node that went from Velrod while Velrod read it is left out, with no error
	if _, err := pool.Exec(t.Context(), `DELETE FROM nodes WHERE id = $1`, worker); err != nil {
		t.Fatal(err)
	}
	if err := store.write(t.Context(), []Sample{{NodeID: worker, At: at}}, []healthUpdate{{nodeID: worker, at: at, read: true}}); err != nil {
		t.Errorf("writing for a deleted node: %v", err)
	}
}

func TestStoreKeepsWhatEachTryFound(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	cp, _ := newNodes(t, pool)
	ctx := t.Context()

	if h, err := store.Health(ctx, cp); err != nil || !h.ReadAt.IsZero() || h.Kubernetes != nil {
		t.Fatalf("before any try: %+v, %v", h, err)
	}
	node := &KubernetesNode{KubeletVersion: "v1.37.4", Capacity: Resources{CPUCores: 2, Memory: 4 << 30},
		Conditions: []Condition{{Type: "Ready", Status: "True", Since: time.Date(2026, 12, 14, 19, 6, 27, 0, time.UTC)}}}
	t0 := time.Date(2026, 12, 14, 20, 0, 0, 0, time.UTC)
	write := func(h healthUpdate) Health {
		t.Helper()
		if err := store.write(ctx, nil, []healthUpdate{h}); err != nil {
			t.Fatal(err)
		}
		got, err := store.Health(ctx, cp)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	booted := time.Date(2026, 12, 14, 3, 38, 52, 0, time.UTC)
	root := Filesystem{Path: "/", Device: "/dev/vda1", Type: "ext4", Size: 20922114048, Used: 2058289152, Inodes: 1302528, InodesUsed: 33158}
	h := write(healthUpdate{nodeID: cp, at: t0, read: true, kubernetes: node, host: &host{booted: booted, filesystems: []Filesystem{root}}})
	if !h.ReadAt.Equal(t0) || h.Problem != "" || h.Kubernetes == nil || h.Kubernetes.KubeletVersion != "v1.37.4" ||
		h.Kubernetes.Conditions[0].Type != "Ready" || !h.KubernetesReadAt.Equal(t0) || !h.BootedAt.Equal(booted) ||
		!reflect.DeepEqual(h.Filesystems, []Filesystem{root}) {
		t.Errorf("after a read: %+v", h)
	}
	// Tries that fail keep when the node was last read, and when they began
	h = write(healthUpdate{nodeID: cp, at: t0.Add(Interval), problem: "Velrod couldn't log in to cp-1."})
	h = write(healthUpdate{nodeID: cp, at: t0.Add(2 * Interval), problem: "Velrod couldn't log in to cp-1 still."})
	if !h.ReadAt.Equal(t0) || h.Problem != "Velrod couldn't log in to cp-1 still." || !h.ProblemSince.Equal(t0.Add(Interval)) ||
		h.Kubernetes == nil || !h.KubernetesReadAt.Equal(t0) || !h.BootedAt.Equal(booted) || len(h.Filesystems) != 1 {
		t.Errorf("after failing: %+v", h)
	}
	h = write(healthUpdate{nodeID: cp, at: t0.Add(3 * Interval), read: true, kubernetes: node})
	if !h.ReadAt.Equal(t0.Add(3*Interval)) || h.Problem != "" || !h.ProblemSince.IsZero() {
		t.Errorf("after reading again: %+v", h)
	}
}

func TestStoreLatestSamples(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	cp, worker := newNodes(t, pool)
	now := time.Date(2026, 12, 19, 12, 0, 7, 0, time.UTC)

	// The control plane read every 15 seconds, the worker last read a minute ago, past the reads Velrod may miss
	samples := []Sample{{NodeID: worker, At: now.Add(-time.Minute), CPUCores: ptr(1.0)}}
	for i := range 3 {
		samples = append(samples, Sample{NodeID: cp, At: now.Add(-time.Duration(i) * Interval), CPUCores: ptr(float64(i)), MemoryWorkingSet: ptr[int64](1 << 30)})
	}
	if err := store.write(t.Context(), samples, nil); err != nil {
		t.Fatal(err)
	}
	got, err := store.LatestSamples(t.Context(), []uuid.UUID{cp, worker}, now)
	if err != nil {
		t.Fatal(err)
	}
	if s, ok := got[cp]; len(got) != 1 || !ok || !s.At.Equal(now) || *s.CPUCores != 0 || *s.MemoryWorkingSet != 1<<30 || s.Load != nil {
		t.Errorf("latest samples %+v", got)
	}
}

func TestStoreSeries(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	cp, worker := newNodes(t, pool)
	ctx := t.Context()
	now := time.Date(2026, 12, 14, 12, 0, 7, 0, time.UTC)

	// A sample every 15 seconds for the last 10 minutes, with a minute's gap, and the CPU rising
	var samples []Sample
	for i := range 40 {
		at := now.Truncate(Interval).Add(-time.Duration(39-i) * Interval)
		if i >= 20 && i < 24 {
			continue
		}
		samples = append(samples, Sample{NodeID: cp, At: at, CPUCores: ptr(float64(i)), MemoryWorkingSet: ptr(int64(i) << 20), Processes: ptr[int32](100)},
			Sample{NodeID: worker, At: at, CPUCores: ptr(99.0)})
	}
	if err := store.write(ctx, samples, nil); err != nil {
		t.Fatal(err)
	}

	s, err := store.Series(ctx, cp, RangeHour, now)
	if err != nil {
		t.Fatal(err)
	}
	// Velrod began reading the node 10 minutes ago, so the series starts at its first reading
	if s.Step != Interval || !s.To.Equal(time.Date(2026, 12, 14, 12, 0, 15, 0, time.UTC)) || !s.From.Equal(samples[0].At) {
		t.Errorf("series from %v to %v by %v", s.From, s.To, s.Step)
	}
	if len(s.Points) != 36 || *s.Points[0].CPUCores != 0 || *s.Points[35].CPUCores != 39 || *s.Points[35].Processes != 100 ||
		*s.Points[35].MemoryWorkingSet != 39<<20 || s.Points[35].NetworkReceive != nil {
		t.Fatalf("%d points, first %+v, last %+v", len(s.Points), s.Points[0], s.Points[len(s.Points)-1])
	}

	// Over 30 days too, the 10 minutes are all Velrod has, so they take the step of an hour rather than one 2-hour point
	s, err = store.Series(ctx, cp, RangeMonth, now)
	if err != nil || s.Range != RangeMonth || s.Step != Interval || !s.From.Equal(samples[0].At) || len(s.Points) != 36 {
		t.Fatalf("30 days of a new node: %s by %v from %v, %d points, %v", s.Range, s.Step, s.From, len(s.Points), err)
	}

	// Once Velrod has a reading from before the range, the series covers all of it at its own step, with the gap since
	if err := store.write(ctx, []Sample{{NodeID: cp, At: now.Add(-7 * time.Hour), CPUCores: ptr(1.0)}}, nil); err != nil {
		t.Fatal(err)
	}
	if s, err := store.Series(ctx, cp, RangeHour, now); err != nil || !s.From.Equal(s.To.Add(-time.Hour)) || len(s.Points) != 36 {
		t.Errorf("with an older reading: from %v to %v, %d points, %v", s.From, s.To, len(s.Points), err)
	}

	// Over 6 hours, a point a minute: the average, and the peak
	s, err = store.Series(ctx, cp, Range6h, now)
	if err != nil {
		t.Fatal(err)
	}
	last := s.Points[len(s.Points)-1]
	if s.Step != time.Minute || !s.From.Equal(s.To.Add(-6*time.Hour)) || len(s.Points) != 11 || !last.At.Equal(time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)) ||
		*last.CPUCores != 39 || *last.CPUCoresPeak != 39 {
		t.Errorf("6h: %d points, last %+v", len(s.Points), last)
	}
	prev := s.Points[len(s.Points)-2]
	if *prev.CPUCores != 36.5 || *prev.CPUCoresPeak != 38 || *prev.MemoryWorkingSetPeak != 38<<20 {
		t.Errorf("the minute before: cpu %v, peak %v, memory peak %v", *prev.CPUCores, *prev.CPUCoresPeak, *prev.MemoryWorkingSetPeak)
	}

	if _, err := store.Series(ctx, cp, "2h", now); err != ErrUnknownRange {
		t.Errorf("unknown range: %v", err)
	}
}

func TestStoreAveragesAndForgets(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	cp, _ := newNodes(t, pool)
	ctx := t.Context()
	now := time.Date(2026, 12, 14, 12, 7, 0, 0, time.UTC)

	// Samples over the last 3 days, every 5 minutes, with CPU alternating 1 and 3
	var samples []Sample
	for at := now.Add(-72 * time.Hour); at.Before(now); at = at.Add(150 * time.Second) {
		cpu := 1.0
		if at.Unix()/150%2 == 1 {
			cpu = 3
		}
		samples = append(samples, Sample{NodeID: cp, At: at, CPUCores: &cpu})
	}
	if err := store.write(ctx, samples, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.average(ctx, now); err != nil {
		t.Fatal(err)
	}
	var buckets int
	var first, last time.Time
	var avg, peak float64
	if err := pool.QueryRow(ctx, `SELECT count(*), min(bucket), max(bucket) FROM node_samples_5m`).Scan(&buckets, &first, &last); err != nil {
		t.Fatal(err)
	}
	// From the 5 minutes holding the oldest sample Velrod keeps, up to the 5 minutes that ended last
	if !first.Equal(now.Add(-RawRetention).Truncate(averageStep)) || !last.Equal(now.Truncate(averageStep).Add(-averageStep)) || buckets != 48*12 {
		t.Errorf("%d buckets, %v to %v", buckets, first, last)
	}
	if err := pool.QueryRow(ctx, `SELECT cpu_cores, cpu_cores_peak FROM node_samples_5m WHERE bucket = $1`, last).Scan(&avg, &peak); err != nil || avg != 2 || peak != 3 {
		t.Errorf("last bucket: average %v, peak %v, %v", avg, peak, err)
	}
	// Averaging again picks up where it left off, and replaces what it averaged before
	if err := store.average(ctx, now.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM node_samples_5m`).Scan(&buckets); err != nil || buckets != 48*12 {
		t.Errorf("%d buckets after averaging again, %v", buckets, err)
	}

	// Over 7 days, the series reads the averages
	s, err := store.Series(ctx, cp, RangeWeek, now)
	if err != nil {
		t.Fatal(err)
	}
	if s.Step != 30*time.Minute || len(s.Points) < 90 || *s.Points[5].CPUCores != 2 || *s.Points[5].CPUCoresPeak != 3 {
		t.Errorf("7d: %d points, %+v", len(s.Points), s.Points[5])
	}

	// Days of samples go once all of them are older than 48 hours, and averages after 30 days
	if _, err := pool.Exec(ctx, `INSERT INTO node_samples_5m (node_id, bucket, cpu_cores) VALUES ($1, $2, 1)`, cp, now.Add(-31*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := store.dropOld(ctx, now); err != nil {
		t.Fatal(err)
	}
	// The 11th ended more than 48 hours ago; the 15th was made ahead of midnight
	if got := partitions(t, pool); len(got) != 4 || got[0] != "node_samples_p20261212" || got[3] != "node_samples_p20261215" {
		t.Errorf("partitions %v", got)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM node_samples_5m WHERE bucket < $1`, now.Add(-AverageRetention)).Scan(&buckets); err != nil || buckets != 0 {
		t.Errorf("%d averages older than 30 days, %v", buckets, err)
	}
}

// Every column comes back as the field it was written from, as read and as averaged.
func TestStoreKeepsEveryColumn(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	cp, _ := newNodes(t, pool)
	ctx := t.Context()
	now := time.Date(2026, 12, 14, 12, 7, 0, 0, time.UTC)
	in := Sample{NodeID: cp, At: time.Date(2026, 12, 14, 12, 1, 0, 0, time.UTC)}
	for i, c := range in.columns() {
		switch f := c.field.(type) {
		case **float64:
			*f = ptr(float64(i) + 0.5)
		case **int64:
			*f = ptr(int64(i+1) << 32)
		case **int32:
			*f = ptr(int32(i + 1))
		default:
			t.Fatalf("column %s holds a %T, which the store doesn't know", c.name, f)
		}
	}
	if err := store.write(ctx, []Sample{in}, nil); err != nil {
		t.Fatal(err)
	}
	s, err := store.Series(ctx, cp, RangeHour, now)
	if err != nil || len(s.Points) != 1 {
		t.Fatalf("read %+v, %v", s.Points, err)
	}
	if read := s.Points[0].Sample; !read.At.Equal(in.At) || !reflect.DeepEqual(read.fields(), in.fields()) {
		t.Errorf("read %+v\nwant %+v", read, in)
	}

	if err := store.average(ctx, now); err != nil {
		t.Fatal(err)
	}
	if s, err = store.Series(ctx, cp, RangeWeek, now); err != nil || len(s.Points) != 1 {
		t.Fatalf("averaged: %+v, %v", s.Points, err)
	}
	if averaged := s.Points[0].Sample; !reflect.DeepEqual(averaged.fields(), in.fields()) {
		t.Errorf("averaged %+v\nwant %+v", averaged, in)
	}
}

func TestStoreKeepsTheClusterState(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	cp, _ := newNodes(t, pool)
	ctx := t.Context()
	var clusterID uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT cluster_id FROM nodes WHERE id = $1`, cp).Scan(&clusterID); err != nil {
		t.Fatal(err)
	}
	if st, err := store.ClusterState(ctx, clusterID); err != nil || !st.ReadAt.IsZero() || st.Snapshot != nil {
		t.Fatalf("before any read: %+v, %v", st, err)
	}
	t0 := time.Date(2026, 12, 15, 13, 14, 0, 0, time.UTC)
	snap := labCluster(t).snapshot(labUsage(t), t0)
	write := func(u stateUpdate) ClusterState {
		t.Helper()
		if err := store.writeState(ctx, u); err != nil {
			t.Fatal(err)
		}
		st, err := store.ClusterState(ctx, clusterID)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}

	st := write(stateUpdate{clusterID: clusterID, at: t0, snapshot: snap})
	if !st.ReadAt.Equal(t0) || st.Problem != "" || st.Snapshot == nil || !reflect.DeepEqual(st.Snapshot.Workloads, snap.Workloads) ||
		len(st.Snapshot.Pods) != 10 || !st.Snapshot.Events[0].At.Equal(snap.Events[0].At) {
		t.Errorf("after a read: %+v", st)
	}
	// Reads that fail keep the last snapshot, and when they began
	write(stateUpdate{clusterID: clusterID, at: t0.Add(time.Minute), problem: "Velrod couldn't read the cluster."})
	st = write(stateUpdate{clusterID: clusterID, at: t0.Add(2 * time.Minute), problem: "Velrod couldn't read the cluster still."})
	if !st.ReadAt.Equal(t0) || st.Problem != "Velrod couldn't read the cluster still." || !st.ProblemSince.Equal(t0.Add(time.Minute)) || st.Snapshot == nil {
		t.Errorf("after failing: %+v", st)
	}
	// A cluster gone from Velrod gets nothing
	gone := uuid.New()
	if err := store.writeState(ctx, stateUpdate{clusterID: gone, at: t0, snapshot: snap}); err != nil {
		t.Errorf("writing for a cluster that's gone: %v", err)
	}
	// Read together, each cluster has its own, and one never read has none
	states, err := store.ClusterStates(ctx, []uuid.UUID{clusterID, gone})
	if err != nil || len(states) != 1 || states[clusterID].Problem != st.Problem || !states[clusterID].ReadAt.Equal(t0) {
		t.Errorf("read together: %+v, %v", states, err)
	}
}

func TestStoreClusterSeries(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	cp, worker := newNodes(t, pool)
	ctx := t.Context()
	var clusterID uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT cluster_id FROM nodes WHERE id = $1`, cp).Scan(&clusterID); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 14, 12, 0, 7, 0, time.UTC)
	var samples []Sample
	for i := range 8 {
		at := now.Truncate(Interval).Add(-time.Duration(7-i) * Interval)
		samples = append(samples, Sample{NodeID: cp, At: at, CPUCores: ptr(float64(i)), MemoryWorkingSet: ptr[int64](1 << 30), MemoryAvailable: ptr[int64](3 << 30)})
		if i%2 == 0 {
			samples = append(samples, Sample{NodeID: worker, At: at, CPUCores: ptr(0.5)})
		}
	}
	if err := store.write(ctx, samples, nil); err != nil {
		t.Fatal(err)
	}
	bounds, nodes, err := store.ClusterSeries(ctx, clusterID, RangeHour, now)
	if err != nil {
		t.Fatal(err)
	}
	// The series start at the cluster's first reading, the control plane's
	if bounds.Step != Interval || !bounds.To.Equal(time.Date(2026, 12, 14, 12, 0, 15, 0, time.UTC)) || !bounds.From.Equal(samples[0].At) || len(nodes) != 2 {
		t.Fatalf("bounds %+v, %d nodes", bounds, len(nodes))
	}
	for _, n := range nodes {
		last := n.Points[len(n.Points)-1]
		switch n.Key {
		case cp:
			if len(n.Points) != 8 || *last.CPUCores != 7 || *last.MemoryWorkingSet != 1<<30 || *last.MemoryAvailable != 3<<30 {
				t.Errorf("cp: %d points, last %+v", len(n.Points), last)
			}
		case worker:
			if len(n.Points) != 4 || *last.CPUCores != 0.5 || last.MemoryWorkingSet != nil {
				t.Errorf("worker: %d points, last %+v", len(n.Points), last)
			}
		}
	}
	if _, _, err := store.ClusterSeries(ctx, clusterID, "2h", now); err != ErrUnknownRange {
		t.Errorf("unknown range: %v", err)
	}
}

func TestStoreTotals(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	cp, worker := newNodes(t, pool)
	ctx := t.Context()
	now := time.Date(2026, 12, 14, 12, 0, 7, 0, time.UTC)
	step := func(i int) time.Time { return now.Truncate(Interval).Add(-time.Duration(3-i) * Interval) }
	var samples []Sample
	for i := range 4 {
		samples = append(samples, Sample{NodeID: cp, At: step(i), CPUCores: ptr(float64(i)), MemoryWorkingSet: ptr[int64](1 << 30)})
		// The worker missed the third read, and had no memory reading at the second
		switch i {
		case 0, 3:
			samples = append(samples, Sample{NodeID: worker, At: step(i), CPUCores: ptr(0.5), MemoryWorkingSet: ptr[int64](512 << 20)})
		case 1:
			samples = append(samples, Sample{NodeID: worker, At: step(i), CPUCores: ptr(0.5)})
		}
	}
	if err := store.write(ctx, samples, nil); err != nil {
		t.Fatal(err)
	}
	bounds, points, err := store.Totals(ctx, []uuid.UUID{cp, worker}, RangeHour, now)
	if err != nil {
		t.Fatal(err)
	}
	// Only where both nodes have both readings
	if bounds.Step != Interval || !bounds.From.Equal(step(0)) || len(points) != 2 || !points[0].At.Equal(step(0)) || *points[0].CPUCores != 0.5 || *points[0].Memory != 1536<<20 ||
		!points[1].At.Equal(step(3)) || *points[1].CPUCores != 3.5 {
		t.Errorf("bounds %+v, points %+v", bounds, points)
	}
	if _, points, err := store.Totals(ctx, []uuid.UUID{cp}, RangeHour, now); err != nil || len(points) != 4 {
		t.Errorf("the control plane alone: %d points, %v", len(points), err)
	}
	if _, points, err := store.Totals(ctx, nil, RangeHour, now); err != nil || len(points) != 0 {
		t.Errorf("no nodes: %+v, %v", points, err)
	}
	if _, _, err := store.Totals(ctx, []uuid.UUID{cp}, "2h", now); err != ErrUnknownRange {
		t.Errorf("unknown range: %v", err)
	}
}

func TestStoreTotalsCountANodeFromItsFirstReading(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	cp, joined := newNodes(t, pool)
	ctx := t.Context()
	now := time.Date(2026, 12, 14, 12, 0, 7, 0, time.UTC)
	step := func(i int) time.Time { return now.Truncate(Interval).Add(-time.Duration(3-i) * Interval) }
	var samples []Sample
	for i := range 4 {
		samples = append(samples, Sample{NodeID: cp, At: step(i), CPUCores: ptr(1.0), MemoryWorkingSet: ptr[int64](1 << 30)})
	}
	// The worker joined at the second step, whose read had no CPU yet, as a first read has none
	samples = append(samples, Sample{NodeID: joined, At: step(1), MemoryWorkingSet: ptr[int64](512 << 20)},
		Sample{NodeID: joined, At: step(2), CPUCores: ptr(0.5), MemoryWorkingSet: ptr[int64](512 << 20)},
		Sample{NodeID: joined, At: step(3), CPUCores: ptr(0.5), MemoryWorkingSet: ptr[int64](512 << 20)})
	if err := store.write(ctx, samples, nil); err != nil {
		t.Fatal(err)
	}
	// Averaging rounds the worker's first full read back to its 5-minute bucket; the raw read stays exact
	if err := store.average(ctx, now); err != nil {
		t.Fatal(err)
	}
	_, points, err := store.Totals(ctx, []uuid.UUID{cp, joined}, RangeHour, now)
	if err != nil {
		t.Fatal(err)
	}
	// The control plane alone until the worker's first full read, then both
	want := []float64{1, 1, 1.5, 1.5}
	if len(points) != len(want) {
		t.Fatalf("points %+v, want %d", points, len(want))
	}
	for i, p := range points {
		if !p.At.Equal(step(i)) || *p.CPUCores != want[i] {
			t.Errorf("point %d: %v %v, want %v %v", i, p.At, *p.CPUCores, step(i), want[i])
		}
	}
}

func TestStoreTotalsCountAnOfflineWorkerWhoseRawReadingsWent(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	cp, worker := newNodes(t, pool)
	ctx := t.Context()
	now := time.Date(2026, 12, 14, 12, 0, 7, 0, time.UTC)
	step := func(i int) time.Time { return now.Truncate(Interval).Add(-time.Duration(3-i) * Interval) }
	var samples []Sample
	for i := range 4 {
		samples = append(samples, Sample{NodeID: cp, At: step(i), CPUCores: ptr(1.0), MemoryWorkingSet: ptr[int64](1 << 30)})
	}
	if err := store.write(ctx, samples, nil); err != nil {
		t.Fatal(err)
	}
	// The worker was read four days ago; its raw samples went with their day's partition, leaving its average
	older := now.Add(-4 * 24 * time.Hour).Truncate(averageStep)
	if _, err := pool.Exec(ctx, `INSERT INTO node_samples_5m (node_id, bucket, cpu_cores, memory_working_set) VALUES ($1, $2, 0.5, $3)`,
		worker, older, int64(512<<20)); err != nil {
		t.Fatal(err)
	}
	_, points, err := store.Totals(ctx, []uuid.UUID{cp, worker}, RangeHour, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(points) != 0 {
		t.Errorf("offline worker with only averages left: %+v, want a gap", points)
	}
	if _, points, err := store.Totals(ctx, []uuid.UUID{cp}, RangeHour, now); err != nil || len(points) != 4 {
		t.Errorf("the control plane alone: %d points, %v", len(points), err)
	}
}

func TestBoundsAreInUTC(t *testing.T) {
	now := time.Date(2026, 12, 14, 15, 0, 7, 0, time.FixedZone("UTC+3", 3*60*60))
	bounds, err := Bounds(RangeHour, now)
	if err != nil || bounds.From.Location() != time.UTC || bounds.To.Location() != time.UTC || !bounds.To.Equal(now.Truncate(Interval).Add(Interval)) {
		t.Errorf("bounds %+v, %v", bounds, err)
	}
}

func TestStoreNodesHealth(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	cp, worker := newNodes(t, pool)
	ctx := t.Context()
	var clusterID uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT cluster_id FROM nodes WHERE id = $1`, cp).Scan(&clusterID); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	k := &KubernetesNode{Capacity: Resources{CPUCores: 2, Memory: 4 << 30}, Conditions: []Condition{{Type: "Ready", Status: "True", Since: at}}}
	if err := store.write(ctx, nil, []healthUpdate{{nodeID: cp, at: at, read: true, kubernetes: k}, {nodeID: worker, at: at, problem: "Velrod couldn't log in."}}); err != nil {
		t.Fatal(err)
	}
	health, err := store.NodesHealth(ctx, []uuid.UUID{clusterID})
	if err != nil {
		t.Fatal(err)
	}
	if h := health[cp]; len(health) != 2 || !h.ReadAt.Equal(at) || !h.Kubernetes.Ready() || h.Kubernetes.Capacity.CPUCores != 2 || h.Problem != "" {
		t.Errorf("control plane %+v, of %d", health[cp], len(health))
	}
	if h := health[worker]; h.Kubernetes != nil || !h.ReadAt.IsZero() || h.Problem != "Velrod couldn't log in." || !h.ProblemSince.Equal(at) {
		t.Errorf("worker %+v", h)
	}
	if health, err := store.NodesHealth(ctx, []uuid.UUID{uuid.New()}); err != nil || len(health) != 0 {
		t.Errorf("another cluster: %+v, %v", health, err)
	}
}
