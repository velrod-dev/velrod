import { keepPreviousData, queryOptions } from '@tanstack/react-query'
import {
  getClusterMetrics,
  getClusterState,
  getGetClusterMetricsQueryKey,
  getGetClusterStateQueryKey,
  getGetNodeHealthQueryKey,
  getGetNodeMetricsQueryKey,
  getGetNodePodsQueryKey,
  getGetOverviewQueryKey,
  getGetWorkloadMetricsQueryKey,
  getListNodesQueryKey,
  getNodeHealth,
  getNodeMetrics,
  getNodePods,
  getOverview,
  getWorkloadMetrics,
  type UsagePoint,
  listNodes,
  type MetricsRange,
  type NodeMetrics,
  type NodeMetricsPoint,
  type Workload,
} from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { runPoll } from '@/lib/setups'

// How often Velrod reads each node, so how often its pages ask again
export const readInterval = 15_000

type Every<T> = (query: { state: { data?: T } }) => number

// How a page's readings keep up: asked again every read, or as often as a run is while busy says Velrod runs something
// on what they show
export function useLiveUpdates(): { refetchInterval: number }
export function useLiveUpdates<T>(busy: (data: T) => boolean): { refetchInterval: Every<T> }
export function useLiveUpdates<T>(busy?: (data: T) => boolean): { refetchInterval: number | Every<T> } {
  const every: Every<T> = (query) => (query.state.data !== undefined && busy?.(query.state.data) ? runPoll : readInterval)
  return { refetchInterval: busy ? every : readInterval }
}

export const nodeHealthQuery = (nodeId: string) =>
  queryOptions({
    queryKey: getGetNodeHealthQueryKey(nodeId),
    queryFn: async ({ signal }) => successData(await getNodeHealth(nodeId, { signal })),
  })

// A new range keeps showing the last one's charts until its own arrive
export const nodeMetricsQuery = (nodeId: string, range: MetricsRange) =>
  queryOptions({
    queryKey: getGetNodeMetricsQueryKey(nodeId, { range }),
    queryFn: async ({ signal }) => successData(await getNodeMetrics(nodeId, { range }, { signal })),
    placeholderData: keepPreviousData,
  })

// Whether a node or cluster has an Overview: Velrod reads it, or did and kept what it read
export const reads = (read: { collected: boolean; readAt?: string }) => read.collected || read.readAt !== undefined

// Whether a workload has every Pod it wants ready
export const workloadReady = (w: Workload) => w.ready >= w.desired

// What Velrod last read of a cluster as a whole, which it reads once a minute
export const clusterStateQuery = (clusterId: string) =>
  queryOptions({
    queryKey: getGetClusterStateQueryKey(clusterId),
    queryFn: async ({ signal }) => successData(await getClusterState(clusterId, { signal })),
  })

export const clusterMetricsQuery = (clusterId: string, range: MetricsRange) =>
  queryOptions({
    queryKey: getGetClusterMetricsQueryKey(clusterId, { range }),
    queryFn: async ({ signal }) => successData(await getClusterMetrics(clusterId, { range }, { signal })),
    placeholderData: keepPreviousData,
  })

export const nodePodsQuery = (nodeId: string, range: MetricsRange) =>
  queryOptions({
    queryKey: getGetNodePodsQueryKey(nodeId, { range }),
    queryFn: async ({ signal }) => successData(await getNodePods(nodeId, { range }, { signal })),
    placeholderData: keepPreviousData,
  })

export const workloadMetricsQuery = (clusterId: string, range: MetricsRange) =>
  queryOptions({
    queryKey: getGetWorkloadMetricsQueryKey(clusterId, { range }),
    queryFn: async ({ signal }) => successData(await getWorkloadMetrics(clusterId, { range }, { signal })),
    placeholderData: keepPreviousData,
  })

type Bounds = { from: string; to: string; step: number }

// Each step of a series, from its first to the one that holds now, with its point where it has one, so a line drawn
// through them breaks over a step without
function steps<P extends { time: string }>(bounds: Bounds, points: P[]) {
  const byTime = new Map(points.map((p) => [Date.parse(p.time), p]))
  const list: { t: number; point?: P }[] = []
  for (let t = Date.parse(bounds.from); t < Date.parse(bounds.to); t += bounds.step * 1000) list.push({ t, point: byTime.get(t) })
  return list
}

// A chart's rows of what a workload used: each of its steps, with its CPU, memory, network and disk where it has a
// reading
export const usageRows = (bounds: Bounds, points: UsagePoint[]): ChartRow[] =>
  steps(bounds, points).map(({ t, point }) => ({
    t,
    cpuCores: point?.cpuCores,
    memory: point?.memory,
    networkReceive: point?.networkReceive,
    networkTransmit: point?.networkTransmit,
    disk: point?.disk,
  }))

// A series' value at each of its steps, none where it has no point
export const stepValues = <P extends { time: string }>(bounds: Bounds, points: P[], value: (point: P) => number | undefined) =>
  steps(bounds, points).map(({ point }) => (point ? value(point) : undefined))

// Every cluster at a glance, for the home page
export const overviewQuery = () =>
  queryOptions({
    queryKey: getGetOverviewQueryKey(),
    queryFn: async ({ signal }) => successData(await getOverview({ signal })),
  })

// Every node with what Velrod last read of it, which the home page, the Nodes page and each cluster's page share
export const nodesQuery = () =>
  queryOptions({
    queryKey: getListNodesQueryKey(),
    queryFn: async ({ signal }) => successData(await listNodes({ signal })).items,
  })

export const metricsRanges: { value: MetricsRange; label: string }[] = [
  { value: '1h', label: '1 hour' },
  { value: '6h', label: '6 hours' },
  { value: '24h', label: '24 hours' },
  { value: '7d', label: '7 days' },
  { value: '30d', label: '30 days' },
]

// A range as "the last hour" or "the last 7 days" ends it
export const rangeWords: Record<MetricsRange, string> = { '1h': 'hour', '6h': '6 hours', '24h': '24 hours', '7d': '7 days', '30d': '30 days' }

export const isMetricsRange = (value: unknown): value is MetricsRange => metricsRanges.some((r) => r.value === value)

// A chart's row: a step's start, in milliseconds, with its averages, none where Velrod has no sample for it
export type MetricsRow = { t: number } & Omit<NodeMetricsPoint, 'time'>

// A chart's row: the step's start, and each series' value in it
export type ChartRow = { t: number } & { [key: string]: number | undefined }

// A chart's rows: every step of the node's series, with its averages where it has them
export const metricsRows = (m: NodeMetrics): MetricsRow[] =>
  steps(m, m.points).map(({ t, point }) => {
    if (!point) return { t }
    const { time: _time, ...averages } = point
    return { t, ...averages }
  })

// The latest reading of key in rows, from the newest step that has one
export function latestOf(rows: ChartRow[], key: string) {
  for (let i = rows.length - 1; i >= 0; i--) {
    const v = rows[i][key]
    if (v !== undefined) return v
  }
  return undefined
}
