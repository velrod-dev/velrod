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
