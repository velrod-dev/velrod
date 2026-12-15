package metrics

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// podSample is what one of a node's Pods used at a read of its cluster, once a minute.
type podSample struct {
	nodeID                     uuid.UUID
	at                         time.Time
	namespace, name            string
	workloadKind, workloadName string
	cpuCores                   *float64
	memory                     *int64
}

// podSamples are what the snapshot's Pods use, those its kubelets reported, on the nodes nodeIDs names.
func (s *Snapshot) podSamples(nodeIDs map[string]uuid.UUID, at time.Time) []podSample {
	var samples []podSample
	for _, p := range s.Pods {
		id, ok := nodeIDs[p.Node]
		if !ok || (p.CPUCores == nil && p.Memory == nil) {
			continue
		}
		samples = append(samples, podSample{nodeID: id, at: at, namespace: p.Namespace, name: p.Name, workloadKind: p.WorkloadKind,
			workloadName: p.WorkloadName, cpuCores: p.CPUCores, memory: p.Memory})
	}
	return samples
}

// writePods stores Pods' samples in their days' partitions.
func (s *Store) writePods(ctx context.Context, samples []podSample) error {
	if len(samples) == 0 {
		return nil
	}
	rows := make([][]any, len(samples))
	for i, p := range samples {
		if err := s.ensurePartition(ctx, "pod_samples", p.at); err != nil {
			return err
		}
		rows[i] = []any{p.nodeID, p.at, p.namespace, p.name, p.workloadKind, p.workloadName, p.cpuCores, p.memory}
	}
	_, err := s.pool.CopyFrom(ctx, pgx.Identifier{"pod_samples"},
		[]string{"node_id", "at", "namespace", "name", "workload_kind", "workload_name", "cpu_cores", "memory_working_set"}, pgx.CopyFromRows(rows))
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "23503" {
		// A node went from Velrod while Velrod read its cluster
		err = nil
	}
	if err != nil {
		return fmt.Errorf("write pod samples: %w", err)
	}
	return nil
}

// averagePods averages Pods' samples into pod_samples_5m, as average does nodes'.
func (s *Store) averagePods(ctx context.Context, now time.Time) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO pod_samples_5m (node_id, bucket, namespace, name, workload_kind, workload_name, cpu_cores, memory_working_set)
		SELECT node_id, date_bin($3, at, 'epoch'), namespace, name, workload_kind, workload_name, avg(cpu_cores)::real, round(avg(memory_working_set))::bigint
		FROM pod_samples
		WHERE at >= greatest(coalesce((SELECT max(bucket) FROM pod_samples_5m), $1), $1) AND at < $2
		GROUP BY 1, 2, 3, 4, 5, 6
		ON CONFLICT (node_id, namespace, name, bucket) DO UPDATE SET
			workload_kind = EXCLUDED.workload_kind, workload_name = EXCLUDED.workload_name,
			cpu_cores = EXCLUDED.cpu_cores, memory_working_set = EXCLUDED.memory_working_set`,
		now.Add(-PodRawRetention).Truncate(averageStep), now.Truncate(averageStep), averageStep)
	if err != nil {
		return fmt.Errorf("average pod samples: %w", err)
	}
	return nil
}

// podRanges are the steps of Pods' series, which are read a minute apart, so no step falls between two reads
var podRanges = map[Range]time.Duration{RangeHour: time.Minute, Range6h: 2 * time.Minute, RangeDay: 5 * time.Minute,
	RangeWeek: 30 * time.Minute, RangeMonth: 2 * time.Hour}

// UsagePoint is the average of what a Pod, or a workload's Pods together, used over a step starting at At.
type UsagePoint struct {
	At       time.Time
	CPUCores *float64
	Memory   *int64
}

// PodSeries is a Pod's usage over a range.
type PodSeries struct {
	Namespace, Name string
	Points          []UsagePoint
}

// WorkloadSeries is a workload's Pods' usage together over a range.
type WorkloadSeries struct {
	Kind, Namespace, Name string
	Points                []UsagePoint
}

// podBounds are a range's bounds for Pods' series, up to now, and the table that holds them: every sample while
// Velrod keeps them, and the 5-minute averages before that.
func podBounds(r Range, now time.Time) (Series, string, string, error) {
	step, ok := podRanges[r]
	if !ok {
		return Series{}, "", "", ErrUnknownRange
	}
	span := ranges[r].span
	to := now.Truncate(step).Add(step)
	bounds := Series{Range: r, Step: step, From: to.Add(-span), To: to}
	if span > PodRawRetention {
		return bounds, "pod_samples_5m", "bucket", nil
	}
	return bounds, "pod_samples", "at", nil
}

// PodSeries reads the usage of each Pod that ran on the node over r, up to now, oldest first.
func (s *Store) PodSeries(ctx context.Context, nodeID uuid.UUID, r Range, now time.Time) (Series, []PodSeries, error) {
	bounds, table, at, err := podBounds(r, now)
	if err != nil {
		return Series{}, nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT namespace, name, date_bin($4, `+at+`, 'epoch') AS t, avg(cpu_cores)::real, round(avg(memory_working_set))::bigint
		FROM `+table+` WHERE node_id = $1 AND `+at+` >= $2 AND `+at+` < $3 GROUP BY 1, 2, 3 ORDER BY 1, 2, 3`, nodeID, bounds.From, bounds.To, bounds.Step)
	if err != nil {
		return Series{}, nil, err
	}
	defer rows.Close()
	var list []PodSeries
	for rows.Next() {
		var namespace, name string
		var p UsagePoint
		if err := rows.Scan(&namespace, &name, &p.At, &p.CPUCores, &p.Memory); err != nil {
			return Series{}, nil, err
		}
		if len(list) == 0 || list[len(list)-1].Namespace != namespace || list[len(list)-1].Name != name {
			list = append(list, PodSeries{Namespace: namespace, Name: name})
		}
		last := &list[len(list)-1]
		last.Points = append(last.Points, p)
	}
	return bounds, list, rows.Err()
}

// WorkloadSeries reads each of the cluster's workloads' usage over r, up to now: in each step, the sum of its Pods'
// averages, wherever they ran.
func (s *Store) WorkloadSeries(ctx context.Context, clusterID uuid.UUID, r Range, now time.Time) (Series, []WorkloadSeries, error) {
	bounds, table, at, err := podBounds(r, now)
	if err != nil {
		return Series{}, nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT workload_kind, namespace, workload_name, t, sum(cpu)::real, sum(memory)::bigint FROM (
			SELECT p.workload_kind, p.namespace, p.workload_name, p.name, date_bin($4, p.`+at+`, 'epoch') AS t,
				avg(p.cpu_cores) AS cpu, round(avg(p.memory_working_set)) AS memory
			FROM `+table+` p JOIN nodes n ON n.id = p.node_id
			WHERE n.cluster_id = $1 AND p.workload_kind <> '' AND p.`+at+` >= $2 AND p.`+at+` < $3
			GROUP BY 1, 2, 3, 4, 5
		) pods GROUP BY 1, 2, 3, 4 ORDER BY 1, 2, 3, 4`, clusterID, bounds.From, bounds.To, bounds.Step)
	if err != nil {
		return Series{}, nil, err
	}
	defer rows.Close()
	var list []WorkloadSeries
	for rows.Next() {
		var w WorkloadSeries
		var p UsagePoint
		if err := rows.Scan(&w.Kind, &w.Namespace, &w.Name, &p.At, &p.CPUCores, &p.Memory); err != nil {
			return Series{}, nil, err
		}
		if n := len(list); n == 0 || list[n-1].Kind != w.Kind || list[n-1].Namespace != w.Namespace || list[n-1].Name != w.Name {
			list = append(list, w)
		}
		last := &list[len(list)-1]
		last.Points = append(last.Points, p)
	}
	return bounds, list, rows.Err()
}
