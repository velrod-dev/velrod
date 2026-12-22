import { useEffect, useState } from 'react'
import { getStreamProjectLogsUrl, type AppLogLine, type LogsSince } from '@/api/api.gen'
import type { LogConnection } from '@/hooks/use-run-log'

// The most lines kept, the newest, so a chatty service can't take the tab's memory
const keep = 10_000

// A line with a number of its own, which it keeps as older lines go and late ones come in before it
export type NumberedLine = AppLogLine & { number: number }

type State = { url: string; lines: NumberedLine[]; connection: LogConnection; problem?: string }

/**
 * Follows what the project's services print, or one service's: each replica's lines since the range began, then each
 * new one, in time order. A dropped connection starts again from the range's start, in place of what it had.
 */
export function useAppLogs(projectId: string, { service, since }: { service?: string; since: LogsSince }) {
  const url = getStreamProjectLogsUrl(projectId, { service, since })
  const [state, setState] = useState<State>({ url, lines: [], connection: 'connecting' })
  if (state.url !== url) setState({ url, lines: [], connection: 'connecting' })

  useEffect(() => {
    const update = (fn: (s: State) => State) => setState((s) => (s.url === url ? fn(s) : s))
    const source = new EventSource(url)
    let pending: NumberedLine[] = []
    let number = 0
    let dropped = false
    let frame = 0
    const flush = () => {
      frame = 0
      const batch = pending
      pending = []
      update((s) => ({ ...s, lines: merged(s.lines, batch) }))
    }
    source.addEventListener('open', () => {
      // After a reconnect the stream sends its range again, so it replaces what was there, shown yet or not
      const again = dropped
      dropped = false
      if (again) pending = []
      update((s) => ({ ...s, connection: 'open', lines: again ? [] : s.lines }))
    })
    source.addEventListener('log', (e: MessageEvent<string>) => {
      pending.push({ ...(JSON.parse(e.data) as AppLogLine), number: number++ })
      // No frame comes while the tab's in the background, so what waits for one is kept in bounds here
      if (pending.length >= 2 * keep) pending = pending.slice(-keep)
      frame ||= requestAnimationFrame(flush)
    })
    source.addEventListener('problem', (e: MessageEvent<string>) => {
      source.close()
      update((s) => ({ ...s, connection: 'failed', problem: (JSON.parse(e.data) as { detail: string }).detail }))
    })
    source.addEventListener('error', () => {
      dropped = true
      update((s) => (s.connection === 'failed' ? s : { ...s, connection: source.readyState === EventSource.CLOSED ? 'failed' : 'reconnecting' }))
    })
    return () => {
      source.close()
      cancelAnimationFrame(frame)
    }
  }, [url])

  return state
}

// Lines from many replicas come in the order they're read, so each batch goes in by time; most land at the end
function merged(lines: NumberedLine[], batch: NumberedLine[]) {
  batch.sort(byTime)
  const last = lines.at(-1)
  const all = !last || byTime(batch[0], last) >= 0 ? lines.concat(batch) : lines.concat(batch).sort(byTime)
  return all.length > keep ? all.slice(all.length - keep) : all
}

// By the millisecond: the kubelet's times trim their trailing zeros, so their text doesn't sort
const byTime = (a: AppLogLine, b: AppLogLine) => Date.parse(a.at) - Date.parse(b.at)
