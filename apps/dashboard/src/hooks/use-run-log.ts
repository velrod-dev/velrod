import { useEffect, useEffectEvent, useState } from 'react'
import type { LogLine } from '@/api/api.gen'
import { isFinished } from '@/lib/prechecks'

export type LogConnection = 'connecting' | 'open' | 'reconnecting' | 'ended' | 'failed'

// Where a run is; the checks and setup go through the same ones
export type RunStatus = 'queued' | 'running' | 'done' | 'failed'

type State<S> = { url: string | null; lines: LogLine[]; status?: S; connection: LogConnection }

// The statuses a check, setup or rollback ends at
const runEnds = ['done', 'failed'] as const

/**
 * Follows a run's log from its stream URL, as the API sends it: every line so far, then each new one, with the run's
 * status. onEnd runs once the run reaches one of ends, when the stream ends: done or failed, unless the run is one,
 * such as a release, whose statuses are its own. A null URL follows nothing; a new URL starts from nothing rather
 * than showing the last run's lines.
 */
export function useRunLog<S extends string = RunStatus, E extends S = (typeof runEnds)[number] & S>(
  url: string | null,
  onEnd: (status: E) => void,
  ends: readonly E[] = runEnds as unknown as readonly E[],
) {
  const [state, setState] = useState<State<S>>({ url, lines: [], connection: 'connecting' })
  if (state.url !== url) setState({ url, lines: [], connection: 'connecting' })
  const ended = useEffectEvent(onEnd)

  useEffect(() => {
    if (!url) return
    // Only this URL's state, in case a late event arrives after it changed
    const update = (fn: (s: State<S>) => State<S>) => setState((s) => (s.url === url ? fn(s) : s))
    const source = new EventSource(url)
    let pending: LogLine[] = []
    let frame = 0
    const flush = () => {
      frame = 0
      const batch = pending
      pending = []
      update((s) => ({ ...s, lines: s.lines.concat(batch) }))
    }

    source.addEventListener('open', () => update((s) => ({ ...s, connection: 'open' })))
    source.addEventListener('log', (e: MessageEvent<string>) => {
      pending.push(JSON.parse(e.data) as LogLine)
      // A burst of lines renders once, in the next frame
      frame ||= requestAnimationFrame(flush)
    })
    source.addEventListener('status', (e: MessageEvent<string>) => {
      const next = (JSON.parse(e.data) as { status: S }).status
      update((s) => ({ ...s, status: next }))
      if ((ends as readonly S[]).includes(next)) {
        // Before the API ends the stream, so the browser doesn't reconnect
        source.close()
        update((s) => ({ ...s, connection: 'ended' }))
        ended(next as E)
      }
    })
    // After a dropped connection the browser retries by itself, resuming after the last line it got
    source.addEventListener('error', () =>
      update((s) => ({ ...s, connection: source.readyState === EventSource.CLOSED ? 'failed' : 'reconnecting' })),
    )

    return () => {
      source.close()
      cancelAnimationFrame(frame)
    }
    // The statuses a run ends at are fixed for its kind, so following goes on through a new list of the same ones
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [url])

  return { lines: state.lines, status: state.status, connection: state.connection }
}

// A run as last fetched has its results, but the stream knows its status first
export function displayStatus(fetched: RunStatus, streamed: RunStatus | undefined): RunStatus {
  if (isFinished(fetched) || !streamed) return fetched
  // Finished on the stream while its results load: still running, for a moment
  return isFinished(streamed) ? 'running' : streamed
}
