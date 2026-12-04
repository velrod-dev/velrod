import { useEffect, useEffectEvent, useState } from 'react'
import { getStreamPrecheckLogsUrl, type PrecheckLogLine, type PrecheckRunStatus } from '@/api/api.gen'

export type LogConnection = 'connecting' | 'open' | 'reconnecting' | 'ended' | 'failed'

/**
 * Follows a run's log as the API streams it: every line so far, then each new one, with the run's status. onEnd
 * runs once the run is done or failed, when the stream ends.
 */
export function useRunLog(runId: string, onEnd: () => void) {
  const [lines, setLines] = useState<PrecheckLogLine[]>([])
  const [status, setStatus] = useState<PrecheckRunStatus>()
  const [connection, setConnection] = useState<LogConnection>('connecting')
  const ended = useEffectEvent(onEnd)

  useEffect(() => {
    const source = new EventSource(getStreamPrecheckLogsUrl(runId))
    let pending: PrecheckLogLine[] = []
    let frame = 0
    const flush = () => {
      frame = 0
      const batch = pending
      pending = []
      setLines((current) => current.concat(batch))
    }

    source.addEventListener('open', () => setConnection('open'))
    source.addEventListener('log', (e: MessageEvent<string>) => {
      pending.push(JSON.parse(e.data) as PrecheckLogLine)
      // A burst of lines renders once, in the next frame
      frame ||= requestAnimationFrame(flush)
    })
    source.addEventListener('status', (e: MessageEvent<string>) => {
      const next = (JSON.parse(e.data) as { status: PrecheckRunStatus }).status
      setStatus(next)
      if (next === 'done' || next === 'failed') {
        // Before the API ends the stream, so the browser doesn't reconnect
        source.close()
        setConnection('ended')
        ended()
      }
    })
    // After a dropped connection the browser retries by itself, resuming after the last line it got
    source.addEventListener('error', () => setConnection(source.readyState === EventSource.CLOSED ? 'failed' : 'reconnecting'))

    return () => {
      source.close()
      cancelAnimationFrame(frame)
    }
  }, [runId])

  return { lines, status, connection }
}
