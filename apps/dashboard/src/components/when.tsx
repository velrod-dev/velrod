import { ago, finishedFormat } from '@/lib/format'
import { usePaused } from '@/lib/metrics'

// When something happened: "12 seconds ago" while the page updates, and the date and time while it's paused, since
// nothing then keeps "ago" true
export function When({ time }: { time: string }) {
  const at = finishedFormat.format(new Date(time))
  const paused = usePaused()
  return (
    <time dateTime={time} title={paused ? undefined : at}>
      {paused ? at : ago(time)}
    </time>
  )
}
