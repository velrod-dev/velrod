import { useVirtualizer } from '@tanstack/react-virtual'
import { ArrowDownIcon, ArrowUpIcon, WrapTextIcon } from 'lucide-react'
import { useCallback, useEffect, useRef, type CSSProperties, type ReactNode } from 'react'
import type { LogLevel } from '@/api/api.gen'
import { Button } from '@/components/ui/button'
import type { LogRow } from '@/lib/logs'
import { cn } from '@/lib/utils'

// The width of one character of text-xs Geist Mono, to size the time and source columns
const charWidth = 7.2
// Close enough to the end to count as there: new lines keep the view on them
const followThreshold = 40

const levelBars: Record<LogLevel, string> = {
  info: 'bg-muted-foreground/40',
  success: 'bg-success',
  warning: 'bg-warning',
  error: 'bg-destructive',
}

// Spoken before a line, since the bar's color says it only to the eye
const levelWords: Partial<Record<LogLevel, string>> = { warning: 'Warning: ', error: 'Error: ' }

/**
 * A log as a table of time, source and message, virtualized so long logs stay fast. It follows new lines while
 * the end is in view; scrolling up stops that, and the jump buttons go to either end. It runs edge to edge and
 * fills the height it's given, so the parent sizes it.
 */
export function LogTable({
  rows,
  label,
  formatTime,
  timeChars,
  sourceChars,
  highlight = '',
  wrap,
  onWrapChange,
  empty,
  className,
}: {
  rows: LogRow[]
  // Names the scrolling region for screen readers
  label: string
  formatTime: (time: string) => string
  timeChars: number
  // The source column's width, from the longest source in the whole log so filtering doesn't move it; 0 hides it
  sourceChars: number
  highlight?: string
  wrap: boolean
  onWrapChange: (wrap: boolean) => void
  empty: ReactNode
  className?: string
}) {
  const scrollRef = useRef<HTMLDivElement>(null)
  const hasSource = sourceChars > 0

  // oxlint-disable-next-line react/incompatible-library -- React Compiler isn't used here, so nothing gets memoized
  const virtualizer = useVirtualizer({
    count: rows.length,
    getScrollElement: () => scrollRef.current,
    getItemKey: useCallback((index: number) => rows[index].id, [rows]),
    // One line of text-xs at 18px, with its padding
    estimateSize: () => 26,
    overscan: 20,
    anchorTo: 'end',
    followOnAppend: true,
    scrollEndThreshold: followThreshold,
    // flushSync from a layout effect makes React 19 warn
    useFlushSync: false,
  })
  const following = virtualizer.isAtEnd(followThreshold)

  // The virtualizer follows new lines, but not the log's box shrinking, as when a row above it grows: follow that too
  useEffect(() => {
    const el = scrollRef.current
    if (!el) return
    let atEnd = true
    const onScroll = () => {
      atEnd = el.scrollHeight - el.clientHeight - el.scrollTop <= followThreshold
    }
    const resize = new ResizeObserver(() => {
      if (atEnd) virtualizer.scrollToEnd()
    })
    el.addEventListener('scroll', onScroll, { passive: true })
    resize.observe(el)
    return () => {
      el.removeEventListener('scroll', onScroll)
      resize.disconnect()
    }
  }, [virtualizer])
  const atTop = (virtualizer.scrollOffset ?? 0) < 1
  // A log that fits needs no jumping
  const scrollable = !(atTop && virtualizer.isAtEnd(0))

  // After a jump the button pressed may be disabled, so focus moves to the log rather than the page
  const jump = (to: 'oldest' | 'latest') => {
    if (to === 'latest') virtualizer.scrollToEnd()
    else virtualizer.scrollToOffset(0)
    scrollRef.current?.focus()
  }

  const style = {
    '--log-time': `${Math.max(6, timeChars) * charWidth}px`,
    '--log-source': `${Math.min(32, Math.max(6, sourceChars)) * charWidth}px`,
  } as CSSProperties
  const columns = cn(
    'grid grid-cols-[var(--log-time)_minmax(0,1fr)] gap-x-4',
    hasSource && 'md:grid-cols-[var(--log-time)_var(--log-source)_minmax(0,1fr)]',
  )

  return (
    <div style={style} className={cn('relative flex min-h-0 min-w-0 flex-1 flex-col', className)}>
      <div className="flex shrink-0 items-center border-b py-1.5 pe-2 text-xs font-medium">
        {/* The rows say what each part is, so the headings are only for the eye */}
        <div aria-hidden="true" className={cn(columns, 'min-w-0 flex-1 ps-6')}>
          <span>Time</span>
          {hasSource ? <span className="hidden md:block">Source</span> : null}
          <span>Message</span>
        </div>
        <Button
          type="button"
          size="icon-xs"
          variant={wrap ? 'secondary' : 'ghost'}
          aria-pressed={wrap}
          aria-label="Wrap log lines"
          title="Wrap lines"
          onClick={() => onWrapChange(!wrap)}
        >
          <WrapTextIcon aria-hidden="true" className="size-3.5" />
        </Button>
      </div>

      {/* Not a live region: lines come faster than anyone can listen, so the page announces each turn instead */}
      <div
        ref={scrollRef}
        role="log"
        aria-live="off"
        aria-label={label}
        tabIndex={0}
        className="min-h-0 min-w-0 flex-1 overflow-auto overscroll-contain outline-none focus-visible:outline-hidden focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset"
      >
        {rows.length === 0 ? (
          empty
        ) : (
          <div role="list" className="relative w-full" style={{ height: virtualizer.getTotalSize() }}>
            {virtualizer.getVirtualItems().map((item) => {
              const row = rows[item.index]
              return (
                <div
                  key={item.key}
                  ref={virtualizer.measureElement}
                  data-index={item.index}
                  role="listitem"
                  aria-setsize={rows.length}
                  aria-posinset={item.index + 1}
                  className={cn(columns, 'absolute inset-x-0 top-0 py-1 pe-3 ps-6 font-mono text-xs leading-[18px] hover:bg-muted/50')}
                  style={{ transform: `translateY(${item.start}px)` }}
                >
                  <span aria-hidden="true" className={cn('absolute inset-y-0 start-3 w-0.5', levelBars[row.level])} />
                  <time dateTime={row.time} title={row.time} className="whitespace-nowrap text-muted-foreground tabular-nums">
                    {formatTime(row.time)}
                  </time>
                  {hasSource ? (
                    <span title={row.source} className="hidden min-w-0 truncate text-muted-foreground md:block">
                      {row.source}
                    </span>
                  ) : null}
                  <span
                    className={cn(
                      'min-w-0',
                      wrap ? 'whitespace-pre-wrap wrap-anywhere' : 'truncate whitespace-pre',
                    )}
                  >
                    {levelWords[row.level] ? <span className="sr-only">{levelWords[row.level]}</span> : null}
                    {/* Without the source column, on phones, the source leads the message */}
                    {row.source ? (
                      <span className={cn('text-muted-foreground', hasSource && 'md:hidden')}>{row.source} </span>
                    ) : null}
                    <Highlighted text={row.message} query={highlight} />
                  </span>
                </div>
              )
            })}
          </div>
        )}
      </div>

      {rows.length > 0 && scrollable ? (
        <div className="absolute end-4 bottom-4 flex flex-col gap-2">
          <Button
            type="button"
            size="icon"
            variant="outline"
            aria-label="Scroll to oldest"
            title="Scroll to oldest"
            disabled={atTop}
            onClick={() => jump('oldest')}
            className="backdrop-blur-md"
          >
            <ArrowUpIcon aria-hidden="true" />
          </Button>
          <Button
            type="button"
            size="icon"
            variant="outline"
            aria-label="Scroll to latest"
            title="Scroll to latest"
            disabled={following}
            onClick={() => jump('latest')}
            className="backdrop-blur-md"
          >
            <ArrowDownIcon aria-hidden="true" />
          </Button>
        </div>
      ) : null}
    </div>
  )
}

// The text with each case-insensitive match of query marked
function Highlighted({ text, query }: { text: string; query: string }) {
  const q = query.trim().toLowerCase()
  if (!q) return text
  const parts: ReactNode[] = []
  const lower = text.toLowerCase()
  let from = 0
  for (let at = lower.indexOf(q); at !== -1; at = lower.indexOf(q, from)) {
    parts.push(text.slice(from, at), <mark key={at} className="rounded-xs bg-warning/40 text-inherit">{text.slice(at, at + q.length)}</mark>)
    from = at + q.length
  }
  parts.push(text.slice(from))
  return parts
}
