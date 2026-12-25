import { plural } from '@/lib/clusters'

// "worker-1", "worker-1 and worker-2", or past three names "worker-1, worker-2, worker-3 and 4 more"
export function nameList(names: string[]) {
  const shown = names.length > 3 ? [...names.slice(0, 3), `${names.length - 3} more`] : names
  return new Intl.ListFormat('en-GB', { type: 'conjunction' }).format(shown)
}

export function duration(from: string, to: string) {
  const seconds = Math.round((Date.parse(to) - Date.parse(from)) / 1000)
  if (seconds < 1) return 'less than a second'
  if (seconds < 120) return plural(seconds, 'second', 'seconds')
  return plural(Math.round(seconds / 60), 'minute', 'minutes')
}

export const finishedFormat = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' })
export const dayFormat = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium' })

// "1 of 3 nodes isn't ready", or "2 of 3 workloads aren't ready"
export const notReady = (down: number, total: number, things: string) => `${down} of ${total} ${things} ${down === 1 ? "isn't" : "aren't"} ready`

const significant = new Intl.NumberFormat(undefined, { maximumSignificantDigits: 3 })
const cores = new Intl.NumberFormat(undefined, { maximumFractionDigits: 2 })
// Two decimals, but a small amount, such as a Pod's 0.0023 cores, to two significant digits rather than as 0
const smallCores = new Intl.NumberFormat(undefined, { maximumSignificantDigits: 2 })
const share = new Intl.NumberFormat(undefined, { style: 'percent', maximumFractionDigits: 1 })
const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB']

// Bytes in binary units, as Kubernetes counts memory and storage: 1.5 GiB, with a no-break space, so a line that wraps
// never parts the number from its unit
export function formatBytes(bytes: number) {
  let i = 0
  while (Math.abs(bytes) >= 1024 && i < units.length - 1) {
    bytes /= 1024
    i++
  }
  return `${significant.format(bytes)}\u00a0${units[i]}`
}

export const formatRate = (bytesPerSecond: number) => `${formatBytes(bytesPerSecond)}/s`
export const formatCores = (n: number) => (n !== 0 && Math.abs(n) < 0.1 ? smallCores : cores).format(n)
// What follows a number of cores, kept on its line as formatBytes keeps its unit
export const coresUnit = '\u00a0cores'
export const formatShare = (n: number) => share.format(n)
// Counts a second, such as disk operations or dropped packets
export const formatPerSecond = (n: number) => `${cores.format(n)}/s`

// A reading of a total, as "0.08 of 2 cores", or the reading alone when the total isn't known
export function ofTotal(value: number | undefined, total: number | undefined, format: (n: number) => string, unit = '') {
  if (value === undefined) return 'No reading'
  return total === undefined ? `${format(value)}${unit}` : `${format(value)} of ${format(total)}${unit}`
}

// A step of a series, as a tooltip or a table names it, given how many milliseconds it is: to the second where steps
// are under a minute, as over an hour or for a node Velrod just began to read
const toSecond = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'medium' })
const toMinute = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' })
export const stepFormat = (step: number) => (t: number) => (step < 60_000 ? toSecond : toMinute).format(t)

// How long ago time was, as "12 seconds ago"
const relative = new Intl.RelativeTimeFormat(undefined, { numeric: 'auto' })
export function ago(time: string, now = Date.now()) {
  const seconds = Math.round((Date.parse(time) - now) / 1000)
  if (seconds > -60) return relative.format(Math.min(seconds, 0), 'second')
  if (seconds > -3600) return relative.format(Math.round(seconds / 60), 'minute')
  if (seconds > -86400) return relative.format(Math.round(seconds / 3600), 'hour')
  return relative.format(Math.round(seconds / 86400), 'day')
}

// Whether a time has passed
export const isPast = (time: string) => Date.parse(time) <= Date.now()

// The start of the day a time is on, by the reader's own calendar
export const startOfDay = (time: string | number) => new Date(time).setHours(0, 0, 0, 0)

// How far off a day is, as "in 12 days", "tomorrow" or "yesterday"
export const daysAway = (time: string) => relative.format(Math.round((startOfDay(time) - startOfDay(Date.now())) / 86_400_000), 'day')
