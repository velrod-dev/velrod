import { ago, finishedFormat } from '@/lib/format'

// When something happened, as "12 seconds ago", with the date and time on hover
export function When({ time }: { time: string }) {
  return (
    <time dateTime={time} title={finishedFormat.format(new Date(time))}>
      {ago(time)}
    </time>
  )
}
