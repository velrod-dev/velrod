import { keepPreviousData, queryOptions } from '@tanstack/react-query'
import { createContext, useContext } from 'react'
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
  getNodeHealth,
  getNodeMetrics,
  getNodePods,
  getOverview,
  getWorkloadMetrics,
  type ClusterState,
  type MetricsRange,
  type NodeHealth,
  type NodeMetrics,
  type NodeMetricsPoint,
} from '@/api/api.gen'
import { successData } from '@/api/fetch'

// How often Velrod reads each node, so how often its pages ask again
const readInterval = 15_000

// Whether the reader paused the page they're on, to read it as it is; the layout offers that on a page that updates
export const PausedContext = createContext(false)
export const usePaused = () => useContext(PausedContext)

// How often a page's readings ask again: each component that shows them asks through this, so a pause holds them all
export const useReadInterval = () => (usePaused() ? false : readInterval)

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

// Whether the node has an Overview: Velrod reads it, or did and kept what it read
export const readsNode = (health: NodeHealth) => health.collected || health.readAt !== undefined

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

// A series' value at each of its range's steps, none where it has no point, so its line breaks over the gap
export function stepValues<P extends { time: string }>(
  bounds: { from: string; to: string; step: number },
  points: P[],
  value: (point: P) => number | undefined,
) {
  const byTime = new Map(points.map((p) => [Date.parse(p.time), p]))
  const values: (number | undefined)[] = []
  for (let t = Date.parse(bounds.from); t < Date.parse(bounds.to); t += bounds.step * 1000) {
    const p = byTime.get(t)
    values.push(p ? value(p) : undefined)
  }
  return values
}

// Every cluster at a glance, for the home page
export const overviewQuery = () =>
  queryOptions({
    queryKey: getGetOverviewQueryKey(),
    queryFn: async ({ signal }) => successData(await getOverview({ signal })),
  })

// Whether the cluster has an Overview, as a node does
export const readsCluster = (state: ClusterState) => state.collected || state.readAt !== undefined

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

// Every step of the series, so a step without samples breaks the line rather than joining across the gap
export function metricsRows(m: NodeMetrics): MetricsRow[] {
  const points = new Map(m.points.map(({ time, ...p }) => [Date.parse(time), p]))
  const rows: MetricsRow[] = []
  for (let t = Date.parse(m.from); t < Date.parse(m.to); t += m.step * 1000) {
    rows.push({ t, ...points.get(t) })
  }
  return rows
}

const significant = new Intl.NumberFormat(undefined, { maximumSignificantDigits: 3 })
const cores = new Intl.NumberFormat(undefined, { maximumFractionDigits: 2 })
const share = new Intl.NumberFormat(undefined, { style: 'percent', maximumFractionDigits: 1 })
const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB']

// Bytes in binary units, as Kubernetes counts memory and storage: 1.5 GiB
export function formatBytes(bytes: number) {
  let i = 0
  while (Math.abs(bytes) >= 1024 && i < units.length - 1) {
    bytes /= 1024
    i++
  }
  return `${significant.format(bytes)} ${units[i]}`
}

export const formatRate = (bytesPerSecond: number) => `${formatBytes(bytesPerSecond)}/s`

// About five evenly spaced axis ticks from zero, at round values in the unit the axis shows: base 1024 for bytes, in
// KiB, MiB or GiB, base 1000 for the rest. With cover, the last tick reaches past max, to top an axis that fits the data.
export function niceTicks(max: number, base: 1000 | 1024, cover = false) {
  if (!(max > 0)) return [0, 1]
  let unit = 1
  if (base === 1024) while (max / unit >= 1024) unit *= 1024
  const raw = max / unit / 5
  const magnitude = 10 ** Math.floor(Math.log10(raw))
  const step = ([1, 2, 2.5, 5, 10].map((m) => m * magnitude).find((s) => s >= raw) ?? raw) * unit
  const ticks: number[] = []
  for (let i = 0; i * step <= max * (1 + 1e-9); i++) ticks.push(i * step)
  if (cover && ticks.at(-1)! < max) ticks.push(ticks.length * step)
  return ticks
}
// Two decimals, but a small amount, such as a Pod's 0.0023 cores, to two significant digits rather than as 0
const smallCores = new Intl.NumberFormat(undefined, { maximumSignificantDigits: 2 })
export const formatCores = (n: number) => (n !== 0 && Math.abs(n) < 0.1 ? smallCores : cores).format(n)
export const formatShare = (n: number) => share.format(n)
// A reading of a total, as "0.08 of 2 cores", or the reading alone when the total isn't known
export function ofTotal(value: number | undefined, total: number | undefined, format: (n: number) => string, unit = '') {
  if (value === undefined) return 'No reading'
  return total === undefined ? `${format(value)}${unit}` : `${format(value)} of ${format(total)}${unit}`
}

// Counts a second, such as disk operations or dropped packets
export const formatPerSecond = (n: number) => `${cores.format(n)}/s`

// Axis ticks: times of day over a day or less, dates over longer
const timeOfDay = new Intl.DateTimeFormat(undefined, { hour: '2-digit', minute: '2-digit' })
const date = new Intl.DateTimeFormat(undefined, { month: 'short', day: 'numeric' })
export const tickFormat = (range: MetricsRange) => (t: number) => (range === '7d' || range === '30d' ? date : timeOfDay).format(t)

// Time ticks at round local times, the same on every chart of a range: every 10 minutes over an hour, hourly over 6
// hours, every 4 hours over a day, daily over 7 days and every 5 days over 30
const tickHours: Record<MetricsRange, number> = { '1h': 1 / 6, '6h': 1, '24h': 4, '7d': 24, '30d': 120 }
export function timeTicks(range: MetricsRange, from: number, to: number) {
  const hours = tickHours[range]
  const start = new Date(from)
  if (hours >= 24) start.setHours(0, 0, 0, 0)
  else start.setHours(hours >= 1 ? start.getHours() - (start.getHours() % hours) : start.getHours(), 0, 0, 0)
  const ticks: number[] = []
  for (let t = start.getTime(); t < to; t += hours * 3600_000) if (t >= from) ticks.push(t)
  return ticks
}

// A step as the tooltip and the table name it: to the second over an hour, where steps are 15 seconds
const toSecond = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'medium' })
const toMinute = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' })
export const stepFormat = (range: MetricsRange) => (t: number) => (range === '1h' ? toSecond : toMinute).format(t)

// When Velrod last read the node, as "12 seconds ago"
const relative = new Intl.RelativeTimeFormat(undefined, { numeric: 'auto' })
export function ago(time: string, now = Date.now()) {
  const seconds = Math.round((Date.parse(time) - now) / 1000)
  if (seconds > -60) return relative.format(Math.min(seconds, 0), 'second')
  if (seconds > -3600) return relative.format(Math.round(seconds / 60), 'minute')
  if (seconds > -86400) return relative.format(Math.round(seconds / 3600), 'hour')
  return relative.format(Math.round(seconds / 86400), 'day')
}
