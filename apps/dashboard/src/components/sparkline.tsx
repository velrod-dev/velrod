import { Area, AreaChart, YAxis } from 'recharts'
import { cn } from '@/lib/utils'

// A trend too small for axes, beside the value it ends at, which says it in words; so the line itself is hidden from
// assistive technology. A step without a reading breaks the line, and a reading alone between two shows as a dot.
export function Sparkline({ values, max }: { values: (number | undefined)[]; max?: number }) {
  const data = values.map((v, i) => ({ i, v }))
  const lone = (i: number) => values[i] !== undefined && values[i - 1] === undefined && values[i + 1] === undefined
  const top = max ?? Math.max(0, ...values.map((v) => v ?? 0))
  return (
    <span aria-hidden="true" className="block h-8 w-28 shrink-0">
      {/* Not focusable, being hidden */}
      <AreaChart width={112} height={32} data={data} margin={{ top: 2, right: 0, bottom: 2, left: 0 }} accessibilityLayer={false}>
        <YAxis hide domain={[0, top > 0 ? top : 1]} />
        <Area
          dataKey="v"
          type="linear"
          stroke="var(--chart-1)"
          strokeWidth={1.5}
          fill="var(--chart-1)"
          fillOpacity={0.12}
          isAnimationActive={false}
          dot={({ index, cx, cy }) => (lone(index) ? <circle key={index} cx={cx} cy={cy} r={2.5} fill="var(--chart-1)" /> : null)}
          activeDot={false}
        />
      </AreaChart>
    </span>
  )
}

// A value in words, beside the line of how it got there over a range, or under it when stacked
export function Trend({ values, max, text, stacked = false }: { values: (number | undefined)[]; max?: number; text: string; stacked?: boolean }) {
  return (
    <span className={cn('flex flex-wrap items-center gap-x-3 gap-y-1 @max-xl:justify-end', stacked && 'flex-col items-start')}>
      <Sparkline values={values} max={max} />
      <span className="tabular-nums">{text}</span>
    </span>
  )
}
