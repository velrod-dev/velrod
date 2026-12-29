import { useId } from 'react'
import { Area, AreaChart, CartesianGrid, Line, LineChart, XAxis, YAxis, type DotItemDotProps, type TooltipContentProps } from 'recharts'
import { ChartContainer, ChartTooltip, type ChartConfig } from '@/components/ui/chart'
import { ofTotal, stepFormat } from '@/lib/format'
import { latestOf, type ChartRow } from '@/lib/metrics'

export type Series = {
  key: string
  label: string
  // A theme chart color, such as var(--chart-1)
  color: string
  // What the latest value is of, such as the node's capacity, and the unit after both, as in "0.5 of 2 cores"
  total?: number
  unit?: string
}

// One measure over time: an area for a single series, lines for several, on one axis from zero. Its heading names
// each series with its latest value, so no series is told apart by color alone. The time axis runs from the series'
// first step to its latest, so a node Velrod began reading minutes ago fills the chart, and widens as readings come in.
export function MetricChart({
  title,
  heading: Heading = 'h3',
  description,
  hideCaption = false,
  series,
  rows,
  from,
  to,
  step,
  scale,
  format,
}: {
  title: string
  // One level below the heading of what it's about
  heading?: 'h3' | 'h4' | 'h5'
  description?: string
  // Where what's around it says what it shows, its caption is only for a screen reader
  hideCaption?: boolean
  series: Series[]
  rows: ChartRow[]
  from: number
  to: number
  // Milliseconds each row averages
  step: number
  // The axis's top, such as the node's capacity, or else the least it fits the data to; and its units' base
  scale: { max?: number; least?: number; base: 1000 | 1024 }
  format: (value: number) => string
}) {
  const headingId = useId()
  // Each row's point is at its step's start, so the latest is a step before to; a lone step still gets a step's width
  const end = to - step
  const start = Math.min(from, end - step)
  const interval = tickInterval(end - start, step)
  const empty = rows.every((r) => series.every((s) => r[s.key] === undefined))
  const peak = Math.max(scale.least ?? 0, ...rows.flatMap((r) => series.map((s) => r[s.key] ?? 0)))
  const ticks = scale.max ? niceTicks(scale.max, scale.base) : niceTicks(peak, scale.base, true)
  const byTime = new Map(rows.map((r) => [r.t, r]))
  const config = Object.fromEntries(series.map((s) => [s.key, { label: s.label, color: s.color }])) satisfies ChartConfig
  const chartProps = {
    data: rows,
    // Charts of one page share their crosshair, so one time reads across all of them
    syncId: 'node-usage',
    // Half of the top tick's label is above the plot
    margin: { top: 10, right: 8, bottom: 0, left: 0 },
    title: `${title}, ${series.map((s) => s.label).join(', ')}`,
  }
  const axes = (
    <>
      <CartesianGrid vertical={false} />
      <XAxis
        dataKey="t"
        type="number"
        scale="time"
        domain={[start, end]}
        ticks={timeTicks(interval, start, end)}
        tickFormatter={tickFormat(interval)}
        tick={tickStyle}
        tickLine={false}
        axisLine={false}
        minTickGap={40}
      />
      <YAxis
        domain={[0, scale.max ?? ticks.at(-1)!]}
        // Without a reading Recharts drops a given domain, and the axis with it, unless data may overflow it: none can
        allowDataOverflow={empty}
        ticks={ticks}
        interval={0}
        tickFormatter={format}
        tick={tickStyle}
        tickLine={false}
        axisLine={false}
        width="auto"
      />
      <ChartTooltip
        cursor={{ strokeWidth: 1 }}
        isAnimationActive={false}
        content={(props: TooltipContentProps) => (
          <Tooltip active={props.active} row={byTime.get(Number(props.label))} series={series} step={step} format={format} />
        )}
      />
    </>
  )

  return (
    <figure aria-labelledby={headingId} className="flex min-w-0 flex-col gap-2">
      <figcaption className={hideCaption ? 'sr-only' : 'flex flex-col gap-1'}>
        <Heading id={headingId} className="text-sm font-medium">
          {title}
        </Heading>
        {description ? <p className="text-xs text-muted-foreground">{description}</p> : null}
        <ul className="flex flex-wrap gap-x-4 gap-y-1 text-sm">
          {series.map((s) => (
            <li key={s.key} className="flex items-center gap-1.5">
              <span aria-hidden="true" className="h-0.5 w-3 rounded-full" style={{ backgroundColor: s.color }} />
              <span className="text-muted-foreground">{s.label}</span>
              <span className="font-medium tabular-nums">{ofTotal(latestOf(rows, s.key), s.total, format, s.unit)}</span>
            </li>
          ))}
        </ul>
      </figcaption>
      {/* "No readings" sits over an empty chart, which keeps its axes so it reads as one */}
      <div className="relative">
        <ChartContainer config={config} className="aspect-auto h-40 w-full">
          {series.length === 1 ? (
            <AreaChart {...chartProps}>
              {axes}
              <Area
                dataKey={series[0].key}
                name={series[0].label}
                type="linear"
                stroke={`var(--color-${series[0].key})`}
                strokeWidth={2}
                fill={`var(--color-${series[0].key})`}
                fillOpacity={0.12}
                isAnimationActive={false}
                dot={loneDot(rows, series[0].key)}
                activeDot={{ r: 4 }}
              />
            </AreaChart>
          ) : (
            <LineChart {...chartProps}>
              {axes}
              {series.map((s) => (
                <Line
                  key={s.key}
                  dataKey={s.key}
                  name={s.label}
                  type="linear"
                  stroke={`var(--color-${s.key})`}
                  strokeWidth={2}
                  dot={loneDot(rows, s.key)}
                  isAnimationActive={false}
                  activeDot={{ r: 4 }}
                />
              ))}
            </LineChart>
          )}
        </ChartContainer>
        {empty ? (
          <p className="pointer-events-none absolute inset-0 grid place-items-center text-sm text-muted-foreground">No readings</p>
        ) : null}
      </div>
    </figure>
  )
}

// The step under the crosshair: its time, then each series' value first and its name after, keyed by a short line
function Tooltip({
  active,
  row,
  series,
  step,
  format,
}: {
  active: boolean
  row?: ChartRow
  series: Series[]
  step: number
  format: (value: number) => string
}) {
  if (!active || !row) return null
  return (
    <div className="grid min-w-36 gap-1.5 rounded-md border bg-popover px-2.5 py-1.5 text-xs text-popover-foreground shadow-md">
      <p className="text-muted-foreground">{stepFormat(step)(row.t)}</p>
      <ul className="grid gap-1">
        {series.map((s) => {
          const value = row[s.key]
          return (
            <li key={s.key} className="flex items-center gap-1.5">
              <span aria-hidden="true" className="h-0.5 w-3 rounded-full" style={{ backgroundColor: s.color }} />
              <span className="font-medium tabular-nums">{value === undefined ? 'No reading' : format(value)}</span>
              <span className="text-muted-foreground">{s.label}</span>
            </li>
          )
        })}
      </ul>
    </div>
  )
}

// Recharts gives its labels a color of its own inline, which no class changes
const tickStyle = { fill: 'var(--muted-foreground)' }

// About five evenly spaced axis ticks from zero, at round values in the unit the axis shows: base 1024 for bytes, in
// KiB, MiB or GiB, base 1000 for the rest. The last is max itself, in place of a round one too close under it, or with cover,
// a round one past it, to top an axis that fits the data.
function niceTicks(max: number, base: 1000 | 1024, cover = false) {
  if (!(max > 0)) return [0, 1]
  let unit = 1
  if (base === 1024) while (max / unit >= 1024) unit *= 1024
  const raw = max / unit / 5
  const magnitude = 10 ** Math.floor(Math.log10(raw))
  const step = ([1, 2, 2.5, 5, 10].map((m) => m * magnitude).find((s) => s >= raw) ?? raw) * unit
  const ticks: number[] = []
  for (let i = 0; i * step <= max * (1 + 1e-9); i++) ticks.push(i * step)
  const room = max - ticks.at(-1)!
  if (cover) return room > 0 ? [...ticks, ticks.length * step] : ticks
  return [...(room < step * 0.75 ? ticks.slice(0, -1) : ticks), max]
}

// A reading with none on either side, which no line reaches, so it shows as a dot
const loneDot = (rows: ChartRow[], key: Series['key']) =>
  function LoneDot({ index, cx, cy }: DotItemDotProps) {
    const lone = rows[index]?.[key] !== undefined && rows[index - 1]?.[key] === undefined && rows[index + 1]?.[key] === undefined
    return lone ? <circle key={index} cx={cx} cy={cy} r={4} fill={`var(--color-${key})`} /> : null
  }

// Time ticks at round local times, the same on every chart of a page: at the shortest of these intervals, and none
// shorter than a step, that puts at most 7 on the span shown. So a full range ticks every 10 minutes over an hour,
// hourly over 6 hours, every 4 hours over a day, daily over 7 days and every 5 days over 30, and a series a few
// minutes old every 30 seconds or a minute.
const minute = 60_000
const hour = 60 * minute
const day = 24 * hour
const intervals = [0.25, 0.5, 1, 2, 5, 10, 15, 30].map((m) => m * minute).concat([1, 2, 4, 6, 12].map((h) => h * hour), [1, 2, 5, 10].map((d) => d * day))
const tickInterval = (span: number, step: number) => intervals.find((i) => i >= step && span / i <= 7) ?? intervals.at(-1)!

function timeTicks(interval: number, start: number, end: number) {
  const first = new Date(start)
  first.setHours(0, 0, 0, 0)
  const ticks: number[] = []
  if (interval >= day) {
    // By the calendar, so a tick stays at midnight across a change of clocks
    for (const d = first; d.getTime() <= end; d.setDate(d.getDate() + interval / day)) if (d.getTime() >= start) ticks.push(d.getTime())
    return ticks
  }
  const midnight = first.getTime()
  for (let t = midnight + Math.ceil((start - midnight) / interval) * interval; t <= end; t += interval) ticks.push(t)
  return ticks
}

// Axis ticks: dates over days, times of day otherwise, to the second where ticks are under a minute apart
const toSecond = new Intl.DateTimeFormat(undefined, { hour: '2-digit', minute: '2-digit', second: '2-digit' })
const timeOfDay = new Intl.DateTimeFormat(undefined, { hour: '2-digit', minute: '2-digit' })
const date = new Intl.DateTimeFormat(undefined, { month: 'short', day: 'numeric' })
const tickFormat = (interval: number) => (t: number) => (interval >= day ? date : interval < minute ? toSecond : timeOfDay).format(t)
