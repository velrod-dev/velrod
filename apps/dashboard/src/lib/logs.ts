import type { LogLevel } from '@/api/api.gen'

// One line of a log table
export type LogRow = {
  id: number
  // ISO 8601
  time: string
  level: LogLevel
  // Where the line comes from, like a node's name; none for lines about the whole run
  source?: string
  message: string
}

const levelLabels: Record<LogLevel, string> = { info: 'INFO', success: 'OK', warning: 'WARN', error: 'ERROR' }

// Elapsed time since start, as MM:SS, or HH:MM:SS from an hour on
export function formatOffset(time: string, start: string) {
  const seconds = Math.max(0, Math.floor((Date.parse(time) - Date.parse(start)) / 1000))
  const pad = (n: number) => String(n).padStart(2, '0')
  const [h, m, s] = [Math.floor(seconds / 3600), Math.floor(seconds / 60) % 60, seconds % 60]
  return h > 0 ? `${pad(h)}:${pad(m)}:${pad(s)}` : `${pad(m)}:${pad(s)}`
}

// Case-insensitive, in the message or the source
export function matchesFilter(row: LogRow, query: string) {
  const q = query.trim().toLowerCase()
  return !q || row.message.toLowerCase().includes(q) || (row.source?.toLowerCase().includes(q) ?? false)
}

// The log as text, one line per row: time, level, source and message, in aligned columns
export function logsAsText(rows: LogRow[]) {
  const width = Math.max(0, ...rows.map((r) => r.source?.length ?? 0))
  return rows
    .map((r) => `${r.time} ${levelLabels[r.level].padEnd(5)} ${(r.source ?? '').padEnd(width)} ${r.message}`)
    .join('\n')
}

export function downloadText(fileName: string, text: string) {
  const url = URL.createObjectURL(new Blob([text], { type: 'text/plain;charset=utf-8' }))
  const link = Object.assign(document.createElement('a'), { href: url, download: fileName })
  link.click()
  // Once the download has started with it
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}
