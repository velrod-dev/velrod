import { keepPreviousData, queryOptions } from '@tanstack/react-query'
import {
  getGetNodeHealthQueryKey,
  getGetNodeMetricsQueryKey,
  getNodeHealth,
  getNodeMetrics,
  type MetricsRange,
  type NodeHealth,
  type NodeMetrics,
  type NodeMetricsPoint,
} from '@/api/api.gen'
import { successData } from '@/api/fetch'

// How often Velrod reads each node, so how often its pages ask again
export const readInterval = 15_000

export const nodeHealthQuery = (nodeId: string) =>
  queryOptions({
    queryKey: getGetNodeHealthQueryKey(nodeId),
    queryFn: async ({ signal }) => successData(await getNodeHealth(nodeId, { signal })),
    refetchInterval: readInterval,
  })

// A new range keeps showing the last one's charts until its own arrive
export const nodeMetricsQuery = (nodeId: string, range: MetricsRange) =>
  queryOptions({
    queryKey: getGetNodeMetricsQueryKey(nodeId, { range }),
    queryFn: async ({ signal }) => successData(await getNodeMetrics(nodeId, { range }, { signal })),
    refetchInterval: readInterval,
    placeholderData: keepPreviousData,
  })

// Whether the node has an Overview: Velrod reads it, or did and kept what it read
export const readsNode = (health: NodeHealth) => health.collected || health.readAt !== undefined

export const metricsRanges: { value: MetricsRange; label: string }[] = [
  { value: '1h', label: '1 hour' },
  { value: '6h', label: '6 hours' },
  { value: '24h', label: '24 hours' },
  { value: '7d', label: '7 days' },
  { value: '30d', label: '30 days' },
]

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
export const formatCores = (n: number) => cores.format(n)
export const formatShare = (n: number) => share.format(n)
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
