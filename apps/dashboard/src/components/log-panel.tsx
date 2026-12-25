import { DownloadIcon, SearchIcon } from 'lucide-react'
import { useState, type ReactNode } from 'react'
import type { LogLine } from '@/api/api.gen'
import { CopyButton } from '@/components/copy-button'
import { LogTable } from '@/components/log-table'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import type { LogConnection, RunStatus } from '@/hooks/use-run-log'
import { useSearchWriter } from '@/hooks/use-search-writer'
import { searchValue } from '@/lib/form-search'
import { downloadText, formatOffset, logsAsText, matchesFilter, type LogRow, type LogSearch, type LogView } from '@/lib/logs'

const logViewLabels: Record<LogView, string> = { rollback: 'Rollback', gateway: 'Public traffic', certificates: 'Certificates', upgrade: 'Upgrade', setup: 'Setup', checks: 'Checks' }

// A run's log as a table, which can be filtered, then copied or downloaded as shown. With more than one run, it can
// show any of their logs, such as the setup's, the checks' or a rollback's.
export function LogPanel({
  names,
  search,
  lines,
  connection,
  status,
  start,
  label,
  what,
  fileName,
  view,
}: {
  // The nodes' names, by ID, for the lines that come from one
  names: Map<string, string>
  // What the page's URL holds for the log, read once as it opens
  search: LogSearch
  lines: LogLine[]
  connection: LogConnection
  status: RunStatus
  // Times count from here, the start of the run, as in a build log
  start: string
  label: string
  // What runs, for the empty log: "checks", "setup" or "rollback"
  what: string
  fileName: string
  view?: { current: LogView; options: LogView[]; onChange: (view: LogView) => void }
}) {
  const write = useSearchWriter()
  const [query, setQuery] = useState(String(search.filter ?? ''))
  const [wrap, setWrap] = useState(search.wrap ?? true)
  const rows: LogRow[] = lines.map((l) => ({
    id: l.id,
    time: l.time,
    level: l.level,
    source: l.nodeId ? (names.get(l.nodeId) ?? 'node') : undefined,
    message: l.message,
  }))
  const shown = rows.filter((r) => matchesFilter(r, query))
  const last = lines.at(-1)
  const longest = last ? formatOffset(last.time, start) : '00:00'

  let empty: ReactNode
  if (rows.length > 0) empty = <EmptyLog title="No matching lines" text="Clear the filter to see every line." />
  else if (status === 'queued') empty = <EmptyLog title="Waiting for output" text={`The log appears here as the ${what} runs.`} />
  else empty = <EmptyLog title="No lines yet" text="Velrod is connecting to the log." />

  return (
    // Short screens scroll the page rather than squeeze the log below a usable height
    <section aria-labelledby="log-heading" className="flex min-h-72 flex-1 flex-col">
      <h2 id="log-heading" className="sr-only">
        Log
      </h2>
      <div className="flex shrink-0 items-center gap-2 border-b px-4 py-2">
        {view ? (
          // One pressed at a time: which run's log shows
          <div role="group" aria-label="Which log" className="flex shrink-0 gap-0.5 rounded-lg border p-0.5">
            {view.options.map((v) => (
              <button
                key={v}
                type="button"
                aria-pressed={view.current === v}
                onClick={() => view.onChange(v)}
                className="rounded-md px-2.5 py-1 text-sm text-muted-foreground outline-none focus-visible:outline-hidden hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring aria-pressed:bg-muted aria-pressed:font-medium aria-pressed:text-foreground"
              >
                {logViewLabels[v]}
              </button>
            ))}
          </div>
        ) : null}
        <div className="relative min-w-0 flex-1">
          <SearchIcon
            aria-hidden="true"
            className="pointer-events-none absolute top-1/2 start-3 size-4 -translate-y-1/2 text-muted-foreground"
          />
          <Input
            type="search"
            value={query}
            onChange={(e) => {
              const filter = e.target.value
              setQuery(filter)
              write((prev) => ({ ...prev, filter: filter ? searchValue(filter) : undefined }))
            }}
            aria-label="Filter the log"
            placeholder={names.size > 0 ? 'Filter by a node or any text' : 'Filter by any text'}
            autoComplete="off"
            spellCheck={false}
            className="ps-9"
          />
        </div>
        <CopyButton text={() => logsAsText(shown)} label="Copy the log" disabled={shown.length === 0} />
        <Button
          type="button"
          size="icon"
          variant="outline"
          aria-label="Download the log"
          title="Download the log"
          disabled={shown.length === 0}
          onClick={() => downloadText(fileName, `${logsAsText(shown)}\n`)}
        >
          <DownloadIcon aria-hidden="true" />
        </Button>
      </div>
      <ConnectionNote connection={connection} />
      <LogTable
        rows={shown}
        label={label}
        formatTime={(time) => formatOffset(time, start)}
        timeChars={longest.length}
        sourceChars={Math.max(0, ...rows.map((r) => r.source?.length ?? 0))}
        highlight={query}
        wrap={wrap}
        onWrapChange={(next) => {
          setWrap(next)
          write((prev) => ({ ...prev, wrap: next ? undefined : false }))
        }}
        empty={empty}
      />
    </section>
  )
}

function EmptyLog({ title, text }: { title: string; text: string }) {
  return (
    <div className="flex h-full flex-col items-center justify-center gap-1 p-6 text-center">
      <p className="text-sm font-medium">{title}</p>
      <p className="text-sm text-muted-foreground">{text}</p>
    </div>
  )
}

function ConnectionNote({ connection }: { connection: LogConnection }) {
  if (connection === 'reconnecting') {
    return (
      <p className="border-b px-4 py-2 text-sm text-muted-foreground">Lost the connection to Velrod. Reconnecting…</p>
    )
  }
  if (connection === 'failed') {
    return (
      <p className="border-b px-4 py-2 text-sm text-destructive">Couldn't follow the log. Reload the page to try again.</p>
    )
  }
  return null
}

