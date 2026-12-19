package metrics

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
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
	ats := make([]time.Time, len(samples))
	rows := make([][]any, len(samples))
	for i, p := range samples {
		ats[i], rows[i] = p.at, []any{p.nodeID, p.at, p.namespace, p.name, p.workloadKind, p.workloadName, p.cpuCores, p.memory}
	}
	return s.copyIn(ctx, podTables.raw().table, ats,
		[]string{"node_id", "at", "namespace", "name", "workload_kind", "workload_name", "cpu_cores", "memory_working_set"}, rows)
}

// averagePods averages each tier of Pods' samples into the next, as average does nodes': every sample into 5-minute
// averages, then those into 2-hour ones, of what Velrod read before the current 5 minutes. So the 2 hours under way
// have an average of the 5-minute ones so far, which each run averages again. A Pod whose owner changed within a span,
// as when a ReplicaSet adopts it, keeps the latest.
func (s *Store) averagePods(ctx context.Context, now time.Time) error {
	for i, into := range podTables.tiers[1:] {
		from := podTables.tiers[i]
		_, err := s.pool.Exec(ctx, `INSERT INTO `+into.table+` (node_id, bucket, namespace, name, workload_kind, workload_name, cpu_cores, memory_working_set)
			SELECT node_id, date_bin($3, `+from.at+`, 'epoch'), namespace, name, (array_agg(workload_kind ORDER BY `+from.at+` DESC))[1],
				(array_agg(workload_name ORDER BY `+from.at+` DESC))[1], avg(cpu_cores)::real, round(avg(memory_working_set))::bigint
			FROM `+from.table+`
			WHERE `+from.at+` >= greatest(coalesce((SELECT max(bucket) FROM `+into.table+`), $1), $1) AND `+from.at+` < $2
			GROUP BY 1, 2, 3, 4
			ON CONFLICT (node_id, namespace, name, bucket) DO UPDATE SET
				workload_kind = EXCLUDED.workload_kind, workload_name = EXCLUDED.workload_name,
				cpu_cores = EXCLUDED.cpu_cores, memory_working_set = EXCLUDED.memory_working_set`,
			now.Add(-from.keep).Truncate(into.averages), now.Truncate(averageStep), into.averages)
		if err != nil {
			return fmt.Errorf("average pod samples into %s: %w", into.table, err)
		}
	}
	return nil
}

// UsagePoint is the average of what a Pod, or a workload's Pods together, used over a step starting at At.
type UsagePoint struct {
	At       time.Time
	CPUCores *float64
	Memory   *int64
}

func usageAt(p UsagePoint) time.Time { return p.At }

// PodSeries reads the usage of each Pod that ran on the node over r, up to now, oldest first.
func (s *Store) PodSeries(ctx context.Context, nodeID uuid.UUID, r Range, now time.Time) (Series, []PodSeries, error) {
	return readSeries(ctx, s, podTables, r, now, ofNode, nodeID, func(w Series, src tier) ([]PodSeries, time.Time, error) {
		rows, err := s.pool.Query(ctx, `SELECT namespace, name, date_bin($4, `+src.at+`, 'epoch') AS t, avg(cpu_cores)::real, round(avg(memory_working_set))::bigint
			FROM `+src.table+` WHERE node_id = $1 AND `+src.at+` >= $2 AND `+src.at+` < $3 GROUP BY 1, 2, 3 ORDER BY 1, 2, 3`, nodeID, w.From, w.To, w.Step)
		if err != nil {
			return nil, time.Time{}, err
		}
		list, err := collectKeyed(rows, func(row pgx.Rows) (PodKey, UsagePoint, error) {
			var k PodKey
			var p UsagePoint
			err := row.Scan(&k.Namespace, &k.Name, &p.At, &p.CPUCores, &p.Memory)
			return k, p, err
		})
		return list, firstOf(list, usageAt), err
	})
}

// WorkloadSeries reads each of the cluster's workloads' usage over r, up to now: in each step, the sum of its Pods'
// averages, wherever they ran.
func (s *Store) WorkloadSeries(ctx context.Context, clusterID uuid.UUID, r Range, now time.Time) (Series, []WorkloadSeries, error) {
	return readSeries(ctx, s, podTables, r, now, ofCluster, clusterID, func(w Series, src tier) ([]WorkloadSeries, time.Time, error) {
		rows, err := s.pool.Query(ctx, `SELECT workload_kind, namespace, workload_name, t, sum(cpu)::real, sum(memory)::bigint FROM (
				SELECT p.workload_kind, p.namespace, p.workload_name, p.name, date_bin($4, p.`+src.at+`, 'epoch') AS t,
					avg(p.cpu_cores) AS cpu, round(avg(p.memory_working_set)) AS memory
				FROM `+src.table+` p JOIN nodes n ON n.id = p.node_id
				WHERE n.cluster_id = $1 AND p.workload_kind <> '' AND p.`+src.at+` >= $2 AND p.`+src.at+` < $3
				GROUP BY 1, 2, 3, 4, 5
			) pods GROUP BY 1, 2, 3, 4 ORDER BY 1, 2, 3, 4`, clusterID, w.From, w.To, w.Step)
		if err != nil {
			return nil, time.Time{}, err
		}
		list, err := collectKeyed(rows, func(row pgx.Rows) (WorkloadKey, UsagePoint, error) {
			var k WorkloadKey
			var p UsagePoint
			err := row.Scan(&k.Kind, &k.Namespace, &k.Name, &p.At, &p.CPUCores, &p.Memory)
			return k, p, err
		})
		return list, firstOf(list, usageAt), err
	})
}
