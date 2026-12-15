import { useId, type ReactNode } from 'react'
import { Area, AreaChart, CartesianGrid, Line, LineChart, XAxis, YAxis, type TooltipContentProps } from 'recharts'
import type { MetricsRange } from '@/api/api.gen'
import { ChartContainer, ChartTooltip, type ChartConfig } from '@/components/ui/chart'
import { niceTicks, stepFormat, tickFormat, timeTicks, type MetricsRow } from '@/lib/metrics'

export type Series = {
  key: keyof Omit<MetricsRow, 't'>
  label: string
  // A theme chart color, such as var(--chart-1)
  color: string
}

// One measure over time: an area for a single series, lines for several, on one axis from zero. Its heading names
// each series with its latest value, so no series is told apart by color alone.
export function MetricChart({
  title,
  description,
  series,
  rows,
  range,
  from,
  to,
  scale,
  format,
  latest,
}: {
  title: string
  description?: string
  series: Series[]
  rows: MetricsRow[]
  range: MetricsRange
  from: number
  to: number
  // The axis's top, such as the node's capacity, or else the least it fits the data to; and its units' base
  scale: { max?: number; least?: number; base: 1000 | 1024 }
  format: (value: number) => string
  // The latest value of each series, as the heading says it
  latest: (key: Series['key']) => ReactNode
}) {
  const headingId = useId()
  const peak = Math.max(scale.least ?? 0, ...rows.flatMap((r) => series.map((s) => r[s.key] ?? 0)))
  const ticks = scale.max ? niceTicks(scale.max, scale.base) : niceTicks(peak, scale.base, true)
  const byTime = new Map(rows.map((r) => [r.t, r]))
  const config = Object.fromEntries(series.map((s) => [s.key, { label: s.label, color: s.color }])) satisfies ChartConfig
  const chartProps = {
    data: rows,
    // Charts of one page share their crosshair, so one time reads across all of them
    syncId: 'node-usage',
    margin: { top: 4, right: 8, bottom: 0, left: 0 },
    title: `${title}, ${series.map((s) => s.label).join(', ')}`,
  }
  const axes = (
    <>
      <CartesianGrid vertical={false} />
      <XAxis
        dataKey="t"
        type="number"
        scale="time"
        domain={[from, to]}
        ticks={timeTicks(range, from, to)}
        tickFormatter={tickFormat(range)}
        tickLine={false}
        axisLine={false}
        minTickGap={40}
      />
      <YAxis
        domain={[0, scale.max ?? ticks.at(-1)!]}
        ticks={ticks}
        interval={0}
        tickFormatter={format}
        tickLine={false}
        axisLine={false}
        width="auto"
      />
      <ChartTooltip
        cursor={{ strokeWidth: 1 }}
        isAnimationActive={false}
        content={(props: TooltipContentProps) => (
          <Tooltip active={props.active} row={byTime.get(Number(props.label))} series={series} range={range} format={format} />
        )}
      />
    </>
  )

  return (
    <figure aria-labelledby={headingId} className="flex min-w-0 flex-col gap-2">
      <figcaption className="flex flex-col gap-1">
        <h3 id={headingId} className="text-sm font-medium">
          {title}
        </h3>
        {description ? <p className="text-xs text-muted-foreground">{description}</p> : null}
        <ul className="flex flex-wrap gap-x-4 gap-y-1 text-sm">
          {series.map((s) => (
            <li key={s.key} className="flex items-center gap-1.5">
              <span aria-hidden="true" className="h-0.5 w-3 rounded-full" style={{ backgroundColor: s.color }} />
              <span className="text-muted-foreground">{s.label}</span>
              <span className="font-medium tabular-nums">{latest(s.key)}</span>
            </li>
          ))}
        </ul>
      </figcaption>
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
                dot={false}
                isAnimationActive={false}
                activeDot={{ r: 4 }}
              />
            ))}
          </LineChart>
        )}
      </ChartContainer>
    </figure>
  )
}

// The step under the crosshair: its time, then each series' value first and its name after, keyed by a short line
function Tooltip({
  active,
  row,
  series,
  range,
  format,
}: {
  active: boolean
  row?: MetricsRow
  series: Series[]
  range: MetricsRange
  format: (value: number) => string
}) {
  if (!active || !row) return null
  return (
    <div className="grid min-w-36 gap-1.5 rounded-md border bg-popover px-2.5 py-1.5 text-xs text-popover-foreground shadow-md">
      <p className="text-muted-foreground">{stepFormat(range)(row.t)}</p>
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
