package metrics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// partitioned are the tables kept in a partition a day, with how long Velrod keeps each day
var partitioned = map[string]time.Duration{"node_samples": RawRetention, "pod_samples": PodRawRetention}

// averageStep is the span each row of node_samples_5m averages.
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

// values are the sample's node_id, at and columns, as CopyFrom takes them.
func (s Sample) values() []any {
	values := []any{s.NodeID, s.At}
	for _, c := range s.columns() {
		switch f := c.field.(type) {
		case **float64:
			values = append(values, *f)
		case **int64:
			values = append(values, *f)
		case **int32:
			values = append(values, *f)
		}
	}
	return values
}

// fields point to the sample's columns, as Scan takes them.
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

// write stores samples, in their days' partitions, and what each try found.
func (s *Store) write(ctx context.Context, samples []Sample, health []healthUpdate) error {
	if len(samples) > 0 {
		for _, sm := range samples {
			if err := s.ensurePartition(ctx, "node_samples", sm.At); err != nil {
				return err
			}
		}
		rows := make([][]any, len(samples))
		for i, sm := range samples {
			rows[i] = sm.values()
		}
		_, err := s.pool.CopyFrom(ctx, pgx.Identifier{"node_samples"}, append([]string{"node_id", "at"}, sampleColumns...), pgx.CopyFromRows(rows))
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "23503" {
			// A node went from Velrod while Velrod read it; the next read leaves it out
			err = nil
		}
		if err != nil {
			return fmt.Errorf("write node samples: %w", err)
		}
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
		if h.host != nil {
			booted, filesystems = &h.host.booted, h.host.filesystems
		}
		// Only for nodes still in Velrod, which one may have left while Velrod read it
		b.Queue(`INSERT INTO node_health AS h (node_id, read_at, problem, problem_since, kubernetes, kubernetes_read_at, booted_at, filesystems)
			SELECT $1, $2, $3::text, CASE WHEN $3 IS NULL THEN NULL ELSE $4::timestamptz END, $5, $6, $7, $8
			WHERE EXISTS (SELECT 1 FROM nodes WHERE id = $1)
			ON CONFLICT (node_id) DO UPDATE SET
				read_at = coalesce(EXCLUDED.read_at, h.read_at),
				problem = EXCLUDED.problem,
				problem_since = CASE WHEN EXCLUDED.problem IS NULL THEN NULL ELSE coalesce(h.problem_since, EXCLUDED.problem_since) END,
				kubernetes = coalesce(EXCLUDED.kubernetes, h.kubernetes),
				kubernetes_read_at = coalesce(EXCLUDED.kubernetes_read_at, h.kubernetes_read_at),
				booted_at = coalesce(EXCLUDED.booted_at, h.booted_at),
				filesystems = coalesce(EXCLUDED.filesystems, h.filesystems)`,
			h.nodeID, readAt, problem, h.at, h.kubernetes, kubernetesReadAt, booted, filesystems)
	}
	if err := s.pool.SendBatch(ctx, b).Close(); err != nil {
		return fmt.Errorf("write node health: %w", err)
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
		now.Add(-RawRetention).Truncate(averageStep), now.Truncate(averageStep), averageStep)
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

// dropOld drops the days of samples Velrod no longer keeps, once all of a day is older than the table keeps them,
// and the averages older than Velrod keeps them.
func (s *Store) dropOld(ctx context.Context, now time.Time) error {
	for table, keep := range partitioned {
		rows, err := s.pool.Query(ctx, `SELECT c.relname FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
			WHERE i.inhparent = $1::regclass`, table)
		if err != nil {
			return err
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, name := range names {
			d, err := time.Parse("20060102", strings.TrimPrefix(name, table+"_p"))
			if err != nil || d.Add(24*time.Hour).After(now.Add(-keep)) {
				continue
			}
			if _, err := s.pool.Exec(ctx, "DROP TABLE "+pgx.Identifier{name}.Sanitize()); err != nil {
				return fmt.Errorf("drop %s: %w", name, err)
			}
			s.mu.Lock()
			delete(s.partitions, name)
			s.mu.Unlock()
		}
	}
	for table, keep := range map[string]time.Duration{"node_samples_5m": AverageRetention, "pod_samples_5m": PodAverageRetention} {
		if _, err := s.pool.Exec(ctx, `DELETE FROM `+table+` WHERE bucket < $1`, now.Add(-keep)); err != nil {
			return fmt.Errorf("delete old averages from %s: %w", table, err)
		}
	}
	return nil
}

// Health reads what Velrod last found of the node, which is empty until it has tried.
func (s *Store) Health(ctx context.Context, nodeID uuid.UUID) (Health, error) {
	var h Health
	var readAt, problemSince, kubernetesReadAt, bootedAt *time.Time
	var problem *string
	var kubernetes []byte
	err := s.pool.QueryRow(ctx, `SELECT read_at, problem, problem_since, kubernetes, kubernetes_read_at, booted_at, filesystems
		FROM node_health WHERE node_id = $1`, nodeID).Scan(&readAt, &problem, &problemSince, &kubernetes, &kubernetesReadAt, &bootedAt, &h.Filesystems)
	if errors.Is(err, pgx.ErrNoRows) {
		return h, nil
	}
	if err != nil {
		return h, err
	}
	h.ReadAt, h.ProblemSince, h.KubernetesReadAt, h.BootedAt = valueOf(readAt), valueOf(problemSince), valueOf(kubernetesReadAt), valueOf(bootedAt)
	h.Problem = valueOf(problem)
	if kubernetes != nil {
		h.Kubernetes = &KubernetesNode{}
		if err := json.Unmarshal(kubernetes, h.Kubernetes); err != nil {
			return h, fmt.Errorf("read the node's Node: %w", err)
		}
	}
	return h, nil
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

// span is how far back each range goes, and step how long each of its points averages: a few hundred points each
var ranges = map[Range]struct{ span, step time.Duration }{
	RangeHour:  {time.Hour, Interval},
	Range6h:    {6 * time.Hour, time.Minute},
	RangeDay:   {24 * time.Hour, 5 * time.Minute},
	RangeWeek:  {7 * 24 * time.Hour, 30 * time.Minute},
	RangeMonth: {30 * 24 * time.Hour, 2 * time.Hour},
}

// Ranges are the ranges a series can cover, shortest first.
func Ranges() []Range {
	list := make([]Range, 0, len(ranges))
	for r := range ranges {
		list = append(list, r)
	}
	slices.SortFunc(list, func(a, b Range) int { return int(ranges[a].span - ranges[b].span) })
	return list
}

// ErrUnknownRange means a series was asked for over a range Velrod doesn't offer.
var ErrUnknownRange = errors.New("unknown range")

// Series is a node's samples over a range, averaged over each step.
type Series struct {
	Range Range
	Step  time.Duration
	// From and To bound the series: its first step starts at From, and its last, which holds now, ends at To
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

// Series reads the node's samples over r, up to now: every sample while Velrod keeps them, and the 5-minute averages
// before that.
func (s *Store) Series(ctx context.Context, nodeID uuid.UUID, r Range, now time.Time) (Series, error) {
	spec, ok := ranges[r]
	if !ok {
		return Series{}, ErrUnknownRange
	}
	to := now.Truncate(spec.step).Add(spec.step)
	series := Series{Range: r, Step: spec.step, From: to.Add(-spec.span), To: to, Points: []Point{}}

	table, at, cpuPeak, memoryPeak := "node_samples", "at", "cpu_cores", "memory_working_set"
	if spec.span > RawRetention {
		table, at, cpuPeak, memoryPeak = "node_samples_5m", "bucket", "cpu_cores_peak", "memory_working_set_peak"
	}
	columns := (&Sample{}).columns()
	selects := make([]string, len(columns))
	for i, c := range columns {
		selects[i] = c.average()
	}
	rows, err := s.pool.Query(ctx, `SELECT date_bin($4, `+at+`, 'epoch') AS t, `+strings.Join(selects, ", ")+`, max(`+cpuPeak+`), max(`+memoryPeak+`)
		FROM `+table+` WHERE node_id = $1 AND `+at+` >= $2 AND `+at+` < $3 GROUP BY t ORDER BY t`, nodeID, series.From, series.To, spec.step)
	if err != nil {
		return Series{}, err
	}
	series.Points, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Point, error) {
		p := Point{Sample: Sample{NodeID: nodeID}}
		err := row.Scan(slices.Concat([]any{&p.At}, p.fields(), []any{&p.CPUCoresPeak, &p.MemoryWorkingSetPeak})...)
		return p, err
	})
	return series, err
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
	_, err := s.pool.Exec(ctx, `INSERT INTO cluster_state AS c (cluster_id, read_at, problem, problem_since, snapshot)
		SELECT $1, $2, $3::text, CASE WHEN $3 IS NULL THEN NULL ELSE $4::timestamptz END, $5 WHERE EXISTS (SELECT 1 FROM clusters WHERE id = $1)
		ON CONFLICT (cluster_id) DO UPDATE SET
			read_at = coalesce(EXCLUDED.read_at, c.read_at),
			problem = EXCLUDED.problem,
			problem_since = CASE WHEN EXCLUDED.problem IS NULL THEN NULL ELSE coalesce(c.problem_since, EXCLUDED.problem_since) END,
			snapshot = coalesce(EXCLUDED.snapshot, c.snapshot)`,
		u.clusterID, readAt, problem, u.at, u.snapshot)
	if err != nil {
		return fmt.Errorf("write cluster state: %w", err)
	}
	return s.writePods(ctx, u.pods)
}

// ClusterState reads what Velrod last read of the cluster as a whole, which is empty until it has tried.
func (s *Store) ClusterState(ctx context.Context, clusterID uuid.UUID) (ClusterState, error) {
	var st ClusterState
	var readAt, problemSince *time.Time
	var problem *string
	err := s.pool.QueryRow(ctx, `SELECT read_at, problem, problem_since, snapshot FROM cluster_state WHERE cluster_id = $1`,
		clusterID).Scan(&readAt, &problem, &problemSince, &st.Snapshot)
	if errors.Is(err, pgx.ErrNoRows) {
		return st, nil
	}
	st.ReadAt, st.Problem, st.ProblemSince = valueOf(readAt), valueOf(problem), valueOf(problemSince)
	return st, err
}

// Bounds are a nodes' series's range, step and bounds, over r up to now, without its points.
func Bounds(r Range, now time.Time) (Series, error) {
	spec, ok := ranges[r]
	if !ok {
		return Series{}, ErrUnknownRange
	}
	to := now.Truncate(spec.step).Add(spec.step)
	return Series{Range: r, Step: spec.step, From: to.Add(-spec.span), To: to}, nil
}

// NodeSeries is one node's CPU and memory over a range, for a cluster's page.
type NodeSeries struct {
	NodeID uuid.UUID
	Points []Point
}

// ClusterSeries reads the CPU and memory of each of the cluster's nodes over r, up to now, as Series does for one.
// The series share one range, step and bounds, which the first return gives; nodes without samples have none.
func (s *Store) ClusterSeries(ctx context.Context, clusterID uuid.UUID, r Range, now time.Time) (Series, []NodeSeries, error) {
	bounds, err := Bounds(r, now)
	if err != nil {
		return Series{}, nil, err
	}
	spec := ranges[r]
	table, at := "node_samples", "at"
	if spec.span > RawRetention {
		table, at = "node_samples_5m", "bucket"
	}
	rows, err := s.pool.Query(ctx, `SELECT s.node_id, date_bin($4, s.`+at+`, 'epoch') AS t, avg(s.cpu_cores)::real,
			round(avg(s.memory_working_set))::bigint, round(avg(s.memory_available))::bigint
		FROM `+table+` s JOIN nodes n ON n.id = s.node_id
		WHERE n.cluster_id = $1 AND s.`+at+` >= $2 AND s.`+at+` < $3 GROUP BY 1, 2 ORDER BY 1, 2`, clusterID, bounds.From, bounds.To, spec.step)
	if err != nil {
		return Series{}, nil, err
	}
	defer rows.Close()
	var list []NodeSeries
	for rows.Next() {
		var id uuid.UUID
		p := Point{}
		if err := rows.Scan(&id, &p.At, &p.CPUCores, &p.MemoryWorkingSet, &p.MemoryAvailable); err != nil {
			return Series{}, nil, err
		}
		if len(list) == 0 || list[len(list)-1].NodeID != id {
			list = append(list, NodeSeries{NodeID: id})
		}
		p.NodeID = id
		last := &list[len(list)-1]
		last.Points = append(last.Points, p)
	}
	return bounds, list, rows.Err()
}
