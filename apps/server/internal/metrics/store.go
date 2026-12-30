package metrics

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store keeps what Velrod reads of nodes and clusters in Postgres.
type Store struct {
	pool *pgxpool.Pool
	mu   sync.Mutex
	// partitions are the partitions of node_samples and pod_samples, by name, this Store made sure of
	partitions map[string]bool
}

// NewStore returns a Store backed by pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool, partitions: map[string]bool{}}
}

// tier is a table of samples of nodes, or of Pods, kept for keep: every sample, in a partition a day, or their averages
// over a span.
type tier struct {
	table string
	// at is its time column: when a sample was read, or when the span a row averages starts
	at   string
	keep time.Duration
	// averages is the span each row averages, none in the table of every sample
	averages time.Duration
}

// tables are the tiers Velrod keeps the samples of nodes, or of Pods, in: every sample first, then their averages, each
// tier over a longer span, and kept longer, than the one before. steps are how long a point of each range averages.
type tables struct {
	tiers []tier
	steps map[Range]time.Duration
}

// raw is the tier of every sample.
func (t tables) raw() tier { return t.tiers[0] }

var (
	nodeTables = tables{tiers: []tier{{"node_samples", "at", RawRetention, 0}, {"node_samples_5m", "bucket", AverageRetention, averageStep}},
		steps: map[Range]time.Duration{RangeHour: Interval, Range6h: time.Minute, RangeDay: 5 * time.Minute, RangeWeek: 30 * time.Minute,
			RangeMonth: 2 * time.Hour}}
	// Pods are read a minute apart, so no step of theirs falls between two reads. Every Pod's 5-minute averages over
	// 30 days take seconds to read, so 30 days read 2-hour ones.
	podTables = tables{tiers: []tier{{"pod_samples", "at", PodRawRetention, 0}, {"pod_samples_5m", "bucket", PodAverageRetention, averageStep},
		{"pod_samples_2h", "bucket", PodLongAverageRetention, 2 * time.Hour}},
		steps: map[Range]time.Duration{RangeHour: time.Minute, Range6h: 2 * time.Minute, RangeDay: 5 * time.Minute, RangeWeek: 30 * time.Minute,
			RangeMonth: 2 * time.Hour}}
)

// averageStep is the span each row of node_samples_5m and pod_samples_5m averages.
const averageStep = 5 * time.Minute

// column is one of node_samples's columns after node_id and at, which node_samples_5m shares, with the field of a
// Sample it holds.
type column struct {
	name string
	// field points to the Sample's field
	field any
}

// columns are the sample's columns, in node_samples's order.
func (s *Sample) columns() []column {
	return []column{{"cpu_cores", &s.CPUCores}, {"memory_working_set", &s.MemoryWorkingSet}, {"memory_available", &s.MemoryAvailable},
		{"swap_used", &s.SwapUsed}, {"filesystem_used", &s.FilesystemUsed}, {"filesystem_capacity", &s.FilesystemCapacity},
		{"image_filesystem_used", &s.ImageFilesystemUsed}, {"image_filesystem_capacity", &s.ImageFilesystemCapacity},
		{"network_receive", &s.NetworkReceive}, {"network_transmit", &s.NetworkTransmit}, {"network_errors", &s.NetworkErrors},
		{"processes", &s.Processes}, {"processes_max", &s.ProcessesMax}, {"cpu_pressure", &s.CPUPressure},
		{"memory_pressure", &s.MemoryPressure}, {"io_pressure", &s.IOPressure}, {"load", &s.Load}, {"cpu_iowait", &s.CPUIOWait},
		{"cpu_steal", &s.CPUSteal}, {"cpu_busiest_core", &s.CPUBusiestCore}, {"disk_read", &s.DiskRead}, {"disk_written", &s.DiskWritten},
		{"disk_reads", &s.DiskReads}, {"disk_writes", &s.DiskWrites}, {"disk_busy", &s.DiskBusy}, {"network_drops", &s.NetworkDrops}}
}

// sampleColumns are the columns' names
var sampleColumns = func() []string {
	var names []string
	for _, c := range (&Sample{}).columns() {
		names = append(names, c.name)
	}
	return names
}()

// fields point to the sample's columns, which Scan fills, and pgx writes from, a nil field as NULL.
func (s *Sample) fields() []any {
	var fields []any
	for _, c := range s.columns() {
		fields = append(fields, c.field)
	}
	return fields
}

// healthUpdate is what one try at a node found.
type healthUpdate struct {
	nodeID uuid.UUID
	at     time.Time
	// read is whether the kubelet answered
	read bool
	// problem says why the try failed, empty when it worked
	problem string
	// kubernetes is the node's Node, when the API server gave it, and host what the node said of itself, when it did
	kubernetes *KubernetesNode
	host       *host
}

// readOutcome updates what a row of node_health or cluster_state, named cur, says of the latest read: when one last
// worked, and why the latest failed, since when the failures began.
const readOutcome = `read_at = coalesce(EXCLUDED.read_at, cur.read_at),
	problem = EXCLUDED.problem,
	problem_since = CASE WHEN EXCLUDED.problem IS NULL THEN NULL ELSE coalesce(cur.problem_since, EXCLUDED.problem_since) END`

// write stores samples, in their days' partitions, and what each try found.
func (s *Store) write(ctx context.Context, samples []Sample, health []healthUpdate) error {
	ats := make([]time.Time, len(samples))
	rows := make([][]any, len(samples))
	for i := range samples {
		ats[i], rows[i] = samples[i].At, append([]any{samples[i].NodeID, samples[i].At}, samples[i].fields()...)
	}
	if err := s.copyIn(ctx, nodeTables.raw().table, ats, append([]string{"node_id", "at"}, sampleColumns...), rows); err != nil {
		return err
	}

	b := &pgx.Batch{}
	for _, h := range health {
		var readAt, kubernetesReadAt *time.Time
		if h.read {
			readAt = &h.at
		}
		if h.kubernetes != nil {
			kubernetesReadAt = &h.at
		}
		var problem *string
		if h.problem != "" {
			problem = &h.problem
		}
		var booted *time.Time
		var filesystems []Filesystem
		var avx *bool
		if h.host != nil {
			booted, filesystems, avx = &h.host.booted, h.host.filesystems, h.host.avx
		}
		// Only for nodes still in Velrod, which one may have left while Velrod read it
		b.Queue(`INSERT INTO node_health AS cur (node_id, read_at, problem, problem_since, kubernetes, kubernetes_read_at, booted_at, filesystems, avx)
			SELECT $1, $2, $3::text, CASE WHEN $3 IS NULL THEN NULL ELSE $4::timestamptz END, $5, $6, $7, $8, $9
			WHERE EXISTS (SELECT 1 FROM nodes WHERE id = $1)
			ON CONFLICT (node_id) DO UPDATE SET `+readOutcome+`,
				kubernetes = coalesce(EXCLUDED.kubernetes, cur.kubernetes),
				kubernetes_read_at = coalesce(EXCLUDED.kubernetes_read_at, cur.kubernetes_read_at),
				booted_at = coalesce(EXCLUDED.booted_at, cur.booted_at),
				filesystems = coalesce(EXCLUDED.filesystems, cur.filesystems),
				avx = coalesce(EXCLUDED.avx, cur.avx)`,
			h.nodeID, readAt, problem, h.at, h.kubernetes, kubernetesReadAt, booted, filesystems, avx)
	}
	if err := s.pool.SendBatch(ctx, b).Close(); err != nil {
		return fmt.Errorf("write node health: %w", err)
	}
	return nil
}

// copyIn copies rows into table, which keeps a partition a day, making sure of the partitions of the days in ats first.
// A row of a node that went from Velrod while Velrod read it fails the copy, which is no error: the next read leaves
// the node out.
func (s *Store) copyIn(ctx context.Context, table string, ats []time.Time, columns []string, rows [][]any) error {
	if len(rows) == 0 {
		return nil
	}
	for _, at := range ats {
		if err := s.ensurePartition(ctx, table, at); err != nil {
			return err
		}
	}
	_, err := s.pool.CopyFrom(ctx, pgx.Identifier{table}, columns, pgx.CopyFromRows(rows))
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "23503" {
		return nil
	}
	if err != nil {
		return fmt.Errorf("write %s: %w", table, err)
	}
	return nil
}

// day is the start of the UTC day at falls in, which names its partition.
func day(at time.Time) time.Time {
	return at.UTC().Truncate(24 * time.Hour)
}

func partitionName(table string, d time.Time) string {
	return table + "_p" + d.Format("20060102")
}

// ensurePartition makes table's partition for at's day, and the next day's, ahead of midnight.
func (s *Store) ensurePartition(ctx context.Context, table string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range []time.Time{day(at), day(at).Add(24 * time.Hour)} {
		name := partitionName(table, d)
		if s.partitions[name] {
			continue
		}
		_, err := s.pool.Exec(ctx, fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s PARTITION OF %s FOR VALUES FROM ('%s') TO ('%s')`,
			pgx.Identifier{name}.Sanitize(), pgx.Identifier{table}.Sanitize(), d.Format(time.RFC3339), d.Add(24*time.Hour).Format(time.RFC3339)))
		if err != nil {
			return fmt.Errorf("make %s's partition for %s: %w", table, d.Format(time.DateOnly), err)
		}
		s.partitions[name] = true
	}
	return nil
}

// average averages every 5 minutes of samples that ended before now into node_samples_5m, from where it left off,
// going back as far as Velrod keeps samples, from the start of those 5 minutes, which their day's partition still
// holds. Averaging a span again replaces what it gave before.
func (s *Store) average(ctx context.Context, now time.Time) error {
	columns := (&Sample{}).columns()
	selects := make([]string, len(columns))
	updates := make([]string, len(columns))
	for i, c := range columns {
		selects[i] = c.average()
		updates[i] = c.name + " = EXCLUDED." + c.name
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO node_samples_5m (node_id, bucket, `+strings.Join(sampleColumns, ", ")+`, cpu_cores_peak, memory_working_set_peak)
		SELECT node_id, date_bin($3, at, 'epoch'), `+strings.Join(selects, ", ")+`, max(cpu_cores), max(memory_working_set)
		FROM node_samples
		WHERE at >= greatest(coalesce((SELECT max(bucket) FROM node_samples_5m), $1), $1) AND at < $2
		GROUP BY 1, 2
		ON CONFLICT (node_id, bucket) DO UPDATE SET `+strings.Join(updates, ", ")+`,
			cpu_cores_peak = EXCLUDED.cpu_cores_peak, memory_working_set_peak = EXCLUDED.memory_working_set_peak`,
		now.Add(-nodeTables.raw().keep).Truncate(averageStep), now.Truncate(averageStep), averageStep)
	if err != nil {
		return fmt.Errorf("average node samples: %w", err)
	}
	return nil
}

// average is the SQL that averages the column, as the type it has.
func (c column) average() string {
	switch c.field.(type) {
	case **int64:
		return "round(avg(" + c.name + "))::bigint"
	case **int32:
		return "round(avg(" + c.name + "))::integer"
	}
	return "avg(" + c.name + ")::real"
}

// dropOld drops the days of samples Velrod no longer keeps, once all of a day is older than it keeps them, and the
// averages older than it keeps them, of nodes and of Pods.
func (s *Store) dropOld(ctx context.Context, now time.Time) error {
	for _, t := range []tables{nodeTables, podTables} {
		raw := t.raw()
		rows, err := s.pool.Query(ctx, `SELECT c.relname FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
			WHERE i.inhparent = $1::regclass`, raw.table)
		if err != nil {
			return err
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, name := range names {
			d, err := time.Parse("20060102", strings.TrimPrefix(name, raw.table+"_p"))
			if err != nil || d.Add(24*time.Hour).After(now.Add(-raw.keep)) {
				continue
			}
			if _, err := s.pool.Exec(ctx, "DROP TABLE "+pgx.Identifier{name}.Sanitize()); err != nil {
				return fmt.Errorf("drop %s: %w", name, err)
			}
			s.mu.Lock()
			delete(s.partitions, name)
			s.mu.Unlock()
		}
		for _, averaged := range t.tiers[1:] {
			if _, err := s.pool.Exec(ctx, `DELETE FROM `+pgx.Identifier{averaged.table}.Sanitize()+` WHERE `+averaged.at+` < $1`,
				now.Add(-averaged.keep)); err != nil {
				return fmt.Errorf("delete old averages from %s: %w", averaged.table, err)
			}
		}
	}
	return nil
}

// healthColumns are node_health's, h, as scanHealth reads them.
const healthColumns = `h.read_at, h.problem, h.problem_since, h.kubernetes, h.kubernetes_read_at, h.booted_at, h.filesystems, h.avx`

// scanHealth reads healthColumns from row, after the columns before them into first.
func scanHealth(row pgx.Row, first ...any) (Health, error) {
	var h Health
	var readAt, problemSince, kubernetesReadAt, bootedAt *time.Time
	var problem *string
	err := row.Scan(append(first, &readAt, &problem, &problemSince, &h.Kubernetes, &kubernetesReadAt, &bootedAt, &h.Filesystems, &h.AVX)...)
	h.ReadAt, h.ProblemSince, h.KubernetesReadAt, h.BootedAt = valueOf(readAt), valueOf(problemSince), valueOf(kubernetesReadAt), valueOf(bootedAt)
	h.Problem = valueOf(problem)
	return h, err
}

// Health reads what Velrod last found of the node, which is empty until it has tried.
func (s *Store) Health(ctx context.Context, nodeID uuid.UUID) (Health, error) {
	h, err := scanHealth(s.pool.QueryRow(ctx, `SELECT `+healthColumns+` FROM node_health h WHERE h.node_id = $1`, nodeID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Health{}, nil
	}
	return h, err
}

// NodesHealth reads what Velrod last found of each node of the clusters, by node; a node it hasn't tried has none.
func (s *Store) NodesHealth(ctx context.Context, clusterIDs []uuid.UUID) (map[uuid.UUID]Health, error) {
	rows, err := s.pool.Query(ctx, `SELECT h.node_id, `+healthColumns+` FROM node_health h JOIN nodes n ON n.id = h.node_id
		WHERE n.cluster_id = ANY($1)`, clusterIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	health := map[uuid.UUID]Health{}
	for rows.Next() {
		var id uuid.UUID
		h, err := scanHealth(rows, &id)
		if err != nil {
			return nil, err
		}
		health[id] = h
	}
	return health, rows.Err()
}

// LatestSamples reads the latest sample of each of the nodes, by node, if Velrod read it within the reads it may miss
// before what it last read counts as out of date; a node it hasn't read since has none.
func (s *Store) LatestSamples(ctx context.Context, nodeIDs []uuid.UUID, now time.Time) (map[uuid.UUID]Sample, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT ON (node_id) node_id, at, `+strings.Join(sampleColumns, ", ")+`
		FROM node_samples WHERE node_id = ANY($1) AND at > $2 ORDER BY node_id, at DESC`, nodeIDs, now.Add(-overdueReads*Interval))
	if err != nil {
		return nil, err
	}
	samples, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Sample, error) {
		var sample Sample
		err := row.Scan(append([]any{&sample.NodeID, &sample.At}, sample.fields()...)...)
		return sample, err
	})
	latest := make(map[uuid.UUID]Sample, len(samples))
	for _, sample := range samples {
		latest[sample.NodeID] = sample
	}
	return latest, err
}

func valueOf[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

// Range is how far back a series goes.
type Range string

const (
	RangeHour  Range = "1h"
	Range6h    Range = "6h"
	RangeDay   Range = "24h"
	RangeWeek  Range = "7d"
	RangeMonth Range = "30d"
)

// spans are how far back each range goes, in a few hundred points, as tables' steps make them
var spans = map[Range]time.Duration{RangeHour: time.Hour, Range6h: 6 * time.Hour, RangeDay: 24 * time.Hour, RangeWeek: 7 * 24 * time.Hour,
	RangeMonth: 30 * 24 * time.Hour}

// Ranges are the ranges a series can cover, shortest first.
func Ranges() []Range {
	list := slices.Collect(maps.Keys(spans))
	slices.SortFunc(list, func(a, b Range) int { return cmp.Compare(spans[a], spans[b]) })
	return list
}

// ErrUnknownRange means a series was asked for over a range Velrod doesn't offer.
var ErrUnknownRange = errors.New("unknown range")

// Series is a node's samples over a range, averaged over each step.
type Series struct {
	Range Range
	Step  time.Duration
	// From and To bound the series: its first step starts at From, and its last, which holds now, ends at To. From is
	// the range's start, or the first reading when Velrod has none from before it, as of a node it just began to read,
	// whose series then also takes the step of the shortest range that covers its readings.
	From, To time.Time
	// Points are the steps that have samples, oldest first; a step without one is a gap, as when Velrod couldn't read the node
	Points []Point
}

// Point is the average of a node's samples over a step, starting at Time, with the most each step's own CPU and
// memory samples reached as their peaks.
type Point struct {
	Sample
	CPUCoresPeak         *float64
	MemoryWorkingSetPeak *int64
}

// window is the series of the tables' samples over r, up to now, without its points, and the tier its samples come
// from: the finest that keeps all of the range.
func (t tables) window(r Range, now time.Time) (Series, tier, error) {
	span, ok := spans[r]
	if !ok {
		return Series{}, tier{}, ErrUnknownRange
	}
	step := t.steps[r]
	// In UTC, as the times read from the database are, so a series' times never carry the process's own zone
	to := now.UTC().Truncate(step).Add(step)
	src := t.tiers[len(t.tiers)-1]
	if i := slices.IndexFunc(t.tiers, func(tr tier) bool { return tr.keep >= span }); i >= 0 {
		src = t.tiers[i]
	}
	return Series{Range: r, Step: step, From: to.Add(-span), To: to}, src, nil
}

// Bounds are the range, step and bounds of a node's series over r, up to now, without its points.
func Bounds(r Range, now time.Time) (Series, error) {
	series, _, err := nodeTables.window(r, now)
	return series, err
}

// owner is what a series reads the samples of: a condition on a table's node_id, with the ID or IDs it names as $1
type owner struct {
	cond string
	id   any
}

func ofNode(id uuid.UUID) owner     { return owner{"node_id = $1", id} }
func ofNodes(ids []uuid.UUID) owner { return owner{"node_id = ANY($1)", ids} }
func ofCluster(id uuid.UUID) owner {
	return owner{"node_id IN (SELECT id FROM nodes WHERE cluster_id = $1)", id}
}

// readSeries reads a series of t's samples of owner over r, up to now, with read, which gives its points and when the
// first starts. When every sample Velrod has of owner falls within the range, as of a node or cluster it just began to
// read, the series starts at its first reading and takes the step of the shortest range that covers them, so its chart
// fills from the first readings with a line, rather than an empty range or, over a month, a single 2-hour dot. A
// sample from before the range keeps it and its step, so a gap after Velrod had read the node still shows as one.
func readSeries[P any](ctx context.Context, s *Store, t tables, r Range, now time.Time, of owner,
	read func(Series, tier) (P, time.Time, error)) (Series, P, error) {
	var none P
	series, src, err := t.window(r, now)
	if err != nil {
		return Series{}, none, err
	}
	mins := make([]string, len(t.tiers))
	for i, tr := range t.tiers {
		mins[i] = `(SELECT min(` + tr.at + `) FROM ` + tr.table + ` WHERE ` + of.cond + `)`
	}
	var earliest *time.Time
	if err := s.pool.QueryRow(ctx, `SELECT least(`+strings.Join(mins, ", ")+`)`, of.id).Scan(&earliest); err != nil {
		return Series{}, none, err
	}
	within := earliest != nil && earliest.After(series.From)
	if within {
		// Shortest first: r covers them, so the search ends there at the latest
		for _, shorter := range Ranges() {
			if w, wsrc, _ := t.window(shorter, now); !w.From.After(*earliest) {
				series, src = w, wsrc
				break
			}
		}
		series.Range = r
	}
	points, first, err := read(series, src)
	if err == nil && within && first.After(series.From) {
		series.From = first
	}
	return series, points, err
}

// firstAt is when the first of points starts, which are oldest first, or the zero time when there are none.
func firstAt[P any](points []P, at func(P) time.Time) time.Time {
	if len(points) == 0 {
		return time.Time{}
	}
	return at(points[0])
}

// firstOf is when the earliest point of any series in list starts, or the zero time when none has one.
func firstOf[K comparable, P any](list []Keyed[K, P], at func(P) time.Time) time.Time {
	var first time.Time
	for _, k := range list {
		if f := firstAt(k.Points, at); !f.IsZero() && (first.IsZero() || f.Before(first)) {
			first = f
		}
	}
	return first
}

func pointAt(p Point) time.Time { return p.At }

// Series reads the node's samples over r, up to now.
func (s *Store) Series(ctx context.Context, nodeID uuid.UUID, r Range, now time.Time) (Series, error) {
	of := ofNode(nodeID)
	series, points, err := readSeries(ctx, s, nodeTables, r, now, of, func(w Series, src tier) ([]Point, time.Time, error) {
		cpuPeak, memoryPeak := "cpu_cores", "memory_working_set"
		if src.averages > 0 {
			cpuPeak, memoryPeak = "cpu_cores_peak", "memory_working_set_peak"
		}
		columns := (&Sample{}).columns()
		selects := make([]string, len(columns))
		for i, c := range columns {
			selects[i] = c.average()
		}
		rows, err := s.pool.Query(ctx, `SELECT date_bin($4, `+src.at+`, 'epoch') AS t, `+strings.Join(selects, ", ")+`, max(`+cpuPeak+`), max(`+memoryPeak+`)
			FROM `+src.table+` WHERE `+of.cond+` AND `+src.at+` >= $2 AND `+src.at+` < $3 GROUP BY t ORDER BY t`, of.id, w.From, w.To, w.Step)
		if err != nil {
			return nil, time.Time{}, err
		}
		points, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Point, error) {
			p := Point{Sample: Sample{NodeID: nodeID}}
			err := row.Scan(slices.Concat([]any{&p.At}, p.fields(), []any{&p.CPUCoresPeak, &p.MemoryWorkingSetPeak})...)
			return p, err
		})
		return points, firstAt(points, pointAt), err
	})
	series.Points = points
	return series, err
}

// ClusterSeries reads the CPU and memory of each of the cluster's nodes over r, up to now, as Series does for one.
// The series share one range, step and bounds, which the first return gives; nodes without samples have none.
func (s *Store) ClusterSeries(ctx context.Context, clusterID uuid.UUID, r Range, now time.Time) (Series, []NodeSeries, error) {
	of := ofCluster(clusterID)
	return readSeries(ctx, s, nodeTables, r, now, of, func(w Series, src tier) ([]NodeSeries, time.Time, error) {
		rows, err := s.pool.Query(ctx, `SELECT node_id, date_bin($4, `+src.at+`, 'epoch') AS t, avg(cpu_cores)::real,
				round(avg(memory_working_set))::bigint, round(avg(memory_available))::bigint
			FROM `+src.table+` WHERE `+of.cond+` AND `+src.at+` >= $2 AND `+src.at+` < $3 GROUP BY 1, 2 ORDER BY 1, 2`, of.id, w.From, w.To, w.Step)
		if err != nil {
			return nil, time.Time{}, err
		}
		list, err := collectKeyed(rows, func(row pgx.Rows) (uuid.UUID, Point, error) {
			var p Point
			err := row.Scan(&p.NodeID, &p.At, &p.CPUCores, &p.MemoryWorkingSet, &p.MemoryAvailable)
			return p.NodeID, p, err
		})
		return list, firstOf(list, pointAt), err
	})
}

// Totals reads the CPU and memory the nodes used together over r, up to now: only at the steps where each node Velrod
// had read in full by then has a reading of both, so a node missing doesn't read as a dip, and one that joins later
// counts from its first reading on, rather than taking the steps before it away. Its first is its first full raw read
// while those remain, or an older average once its raw went, so a worker offline for days still leaves a gap.
func (s *Store) Totals(ctx context.Context, nodeIDs []uuid.UUID, r Range, now time.Time) (Series, []UsagePoint, error) {
	of := ofNodes(nodeIDs)
	raw, averages := nodeTables.raw(), nodeTables.tiers[1]
	firstReadings := `SELECT coalesce(r.node_id, a.node_id) AS node_id,
			CASE WHEN r.at IS NULL THEN a.bucket
				WHEN a.bucket IS NOT NULL AND a.bucket < date_bin($5, r.at, 'epoch') THEN a.bucket
				ELSE r.at END AS at
		FROM (SELECT node_id, min(at) AS at FROM ` + raw.table + `
			WHERE ` + of.cond + ` AND cpu_cores IS NOT NULL AND memory_working_set IS NOT NULL GROUP BY node_id) AS r
		FULL JOIN (SELECT node_id, min(bucket) AS bucket FROM ` + averages.table + `
			WHERE ` + of.cond + ` AND cpu_cores IS NOT NULL AND memory_working_set IS NOT NULL GROUP BY node_id) AS a
		ON a.node_id = r.node_id`
	return readSeries(ctx, s, nodeTables, r, now, of, func(w Series, src tier) ([]UsagePoint, time.Time, error) {
		rows, err := s.pool.Query(ctx, `WITH steps AS (
				SELECT node_id, date_bin($4, `+src.at+`, 'epoch') AS t, avg(cpu_cores) AS cpu, round(avg(memory_working_set)) AS memory
				FROM `+src.table+` WHERE `+of.cond+` AND `+src.at+` >= $2 AND `+src.at+` < $3
				GROUP BY 1, 2 HAVING avg(cpu_cores) IS NOT NULL AND avg(memory_working_set) IS NOT NULL
			), firsts AS (
				SELECT date_bin($4, at, 'epoch') AS t FROM (`+firstReadings+`) AS readings
			) SELECT t, sum(cpu)::real, sum(memory)::bigint FROM steps GROUP BY t
			HAVING count(*) = (SELECT count(*) FROM firsts WHERE firsts.t <= steps.t) ORDER BY t`, of.id, w.From, w.To, w.Step, averageStep)
		if err != nil {
			return nil, time.Time{}, err
		}
		points, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (UsagePoint, error) {
			var p UsagePoint
			return p, row.Scan(&p.At, &p.CPUCores, &p.Memory)
		})
		return points, firstAt(points, usageAt), err
	})
}

// collectKeyed reads rows, ordered by the key each names, into a Keyed for each key, with its points in order.
func collectKeyed[K comparable, P any](rows pgx.Rows, scan func(pgx.Rows) (K, P, error)) ([]Keyed[K, P], error) {
	defer rows.Close()
	var list []Keyed[K, P]
	for rows.Next() {
		key, p, err := scan(rows)
		if err != nil {
			return nil, err
		}
		if n := len(list); n == 0 || list[n-1].Key != key {
			list = append(list, Keyed[K, P]{Key: key})
		}
		list[len(list)-1].Points = append(list[len(list)-1].Points, p)
	}
	return list, rows.Err()
}

// stateUpdate is what one read of a cluster as a whole found: its snapshot, with what each Pod used, or why the read
// failed.
type stateUpdate struct {
	clusterID uuid.UUID
	at        time.Time
	snapshot  *Snapshot
	pods      []podSample
	problem   string
}

// writeState stores what a read of a cluster found, keeping the last snapshot while reads fail.
func (s *Store) writeState(ctx context.Context, u stateUpdate) error {
	var readAt *time.Time
	var problem *string
	if u.snapshot != nil {
		readAt = &u.at
	}
	if u.problem != "" {
		problem = &u.problem
	}
	// Only for a cluster still in Velrod, which it may have left while Velrod read it
	_, err := s.pool.Exec(ctx, `INSERT INTO cluster_state AS cur (cluster_id, read_at, problem, problem_since, snapshot)
		SELECT $1, $2, $3::text, CASE WHEN $3 IS NULL THEN NULL ELSE $4::timestamptz END, $5 WHERE EXISTS (SELECT 1 FROM clusters WHERE id = $1)
		ON CONFLICT (cluster_id) DO UPDATE SET `+readOutcome+`,
			snapshot = coalesce(EXCLUDED.snapshot, cur.snapshot)`,
		u.clusterID, readAt, problem, u.at, u.snapshot)
	if err != nil {
		return fmt.Errorf("write cluster state: %w", err)
	}
	return s.writePods(ctx, u.pods)
}

// ClusterState reads what Velrod last read of the cluster as a whole, which is empty until it has tried.
func (s *Store) ClusterState(ctx context.Context, clusterID uuid.UUID) (ClusterState, error) {
	states, err := s.ClusterStates(ctx, []uuid.UUID{clusterID})
	return states[clusterID], err
}

// ClusterStates reads what Velrod last read of each of the clusters as a whole, by cluster; one it hasn't tried has none.
func (s *Store) ClusterStates(ctx context.Context, clusterIDs []uuid.UUID) (map[uuid.UUID]ClusterState, error) {
	rows, err := s.pool.Query(ctx, `SELECT cluster_id, read_at, problem, problem_since, snapshot FROM cluster_state
		WHERE cluster_id = ANY($1)`, clusterIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	states := map[uuid.UUID]ClusterState{}
	for rows.Next() {
		var id uuid.UUID
		var st ClusterState
		var readAt, problemSince *time.Time
		var problem *string
		if err := rows.Scan(&id, &readAt, &problem, &problemSince, &st.Snapshot); err != nil {
			return nil, err
		}
		st.ReadAt, st.Problem, st.ProblemSince = valueOf(readAt), valueOf(problem), valueOf(problemSince)
		states[id] = st
	}
	return states, rows.Err()
}
