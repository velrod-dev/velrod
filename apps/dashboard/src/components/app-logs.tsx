import { SearchIcon } from 'lucide-react'
import { useId, useState } from 'react'
import type { LogLevel, LogsSince, Service } from '@/api/api.gen'
import { LogTable } from '@/components/log-table'
import { Input } from '@/components/ui/input'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { useAppLogs } from '@/hooks/use-app-logs'
import { matchesFilter, type LogRow } from '@/lib/logs'

const logsSinceOptions: { value: LogsSince; label: string }[] = [
  { value: '15m', label: 'Last 15 minutes' },
  { value: '1h', label: 'Last hour' },
  { value: '6h', label: 'Last 6 hours' },
  { value: '24h', label: 'Last 24 hours' },
]

// What a line says of itself, in the ways apps commonly mark a level; most lines say nothing, and stay plain
const levelPatterns: [RegExp, LogLevel][] = [
  [/\b(level=|"level":\s*")?(error|fatal|panic|crit(ical)?)\b|\[(error|fatal)\]/i, 'error'],
  [/\b(level=|"level":\s*")?(warn(ing)?)\b|\[warn(ing)?\]/i, 'warning'],
]
const levelOf = (text: string): LogLevel => levelPatterns.find(([p]) => p.test(text))?.[1] ?? 'info'

const timeFormat = new Intl.DateTimeFormat(undefined, {
  hour: '2-digit',
  minute: '2-digit',
  second: '2-digit',
  fractionalSecondDigits: 3,
  hourCycle: 'h23',
})

/**
 * What the project's services print, live, as a table of time, replica and line, which follows new lines while the end
 * is in view. Without a fixed service it can show any one of them; the range and filter apply to all.
 */
export function AppLogs({
  projectId,
  services,
  service: fixed,
  label,
}: {
  projectId: string
  services: Service[]
  // Only this service, as the service panel shows
  service?: string
  label: string
}) {
  const id = useId()
  const [picked, setPicked] = useState<string>('')
  const [since, setSince] = useState<LogsSince>('15m')
  const [query, setQuery] = useState('')
  const [wrap, setWrap] = useState(true)
  const service = fixed ?? (picked || undefined)
  const { lines, connection, problem } = useAppLogs(projectId, { service, since })
  const names = new Map(services.map((s) => [s.id, s.name]))

  const all: LogRow[] = lines.map((l) => ({
    id: l.number,
    time: l.at,
    level: levelOf(l.text),
    // The replica by its name's own part, after its service's, which tells two of one service apart
    source: fixed ? l.replica.split('-').at(-1) : `${names.get(l.serviceId) ?? 'Deleted'} ${l.replica.split('-').at(-1)}`,
    message: l.text,
  }))
  const rows = all.filter((r) => matchesFilter(r, query))
  const sourceChars = Math.max(0, ...all.map((r) => r.source?.length ?? 0))

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="flex flex-wrap items-end gap-2 border-b px-4 py-2">
        {fixed ? null : (
          <div className="flex flex-col gap-1">
            <label htmlFor={`${id}-service`} className="text-xs text-muted-foreground">
              Service
            </label>
            <NativeSelect id={`${id}-service`} value={picked} onChange={(e) => setPicked(e.currentTarget.value)}>
              <NativeSelectOption value="">Every service</NativeSelectOption>
              {services.map((s) => (
                <NativeSelectOption key={s.id} value={s.id}>
                  {s.name}
                </NativeSelectOption>
              ))}
            </NativeSelect>
          </div>
        )}
        <div className="flex flex-col gap-1">
          <label htmlFor={`${id}-since`} className="text-xs text-muted-foreground">
            From
          </label>
          <NativeSelect id={`${id}-since`} value={since} onChange={(e) => setSince(e.currentTarget.value as LogsSince)}>
            {logsSinceOptions.map((o) => (
              <NativeSelectOption key={o.value} value={o.value}>
                {o.label}
              </NativeSelectOption>
            ))}
          </NativeSelect>
        </div>
        <div className="flex min-w-48 flex-1 flex-col gap-1">
          <label htmlFor={`${id}-filter`} className="text-xs text-muted-foreground">
            Filter
          </label>
          <div className="relative">
            <SearchIcon aria-hidden="true" className="pointer-events-none absolute start-2.5 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" />
            <Input
              id={`${id}-filter`}
              type="search"
              value={query}
              onChange={(e) => setQuery(e.currentTarget.value)}
              placeholder="error"
              className="ps-8"
            />
          </div>
        </div>
        <p className="ms-auto self-center text-xs text-muted-foreground tabular-nums">
          {connectionWords(connection)}. {rows.length === all.length ? `${all.length} lines` : `${rows.length} of ${all.length} lines`}
        </p>
        {/* Only whether it's live, not each line's count, which would speak with every line */}
        <span role="status" className="sr-only">
          {connectionWords(connection)}
        </span>
      </div>
      {problem ? <p className="border-b px-4 py-2 text-sm text-pretty">{problem}</p> : null}
      <LogTable
        rows={rows}
        label={label}
        formatTime={(t) => timeFormat.format(new Date(t))}
        timeChars={12}
        sourceChars={sourceChars}
        highlight={query}
        wrap={wrap}
        onWrapChange={setWrap}
        className="min-h-0 flex-1"
        empty={
          <p className="px-4 py-6 text-sm text-muted-foreground">
            {query && all.length > 0
              ? `No line has "${query}".`
              : connection === 'connecting'
                ? 'Reading the replicas…'
                : 'Nothing printed in this range yet. New lines show here as they come.'}
          </p>
        }
      />
    </div>
  )
}

function connectionWords(c: ReturnType<typeof useAppLogs>['connection']) {
  switch (c) {
    case 'connecting':
      return 'Connecting'
    case 'reconnecting':
      return 'Reconnecting'
    case 'failed':
    case 'ended':
      return 'Stopped'
    default:
      return 'Live'
  }
}
