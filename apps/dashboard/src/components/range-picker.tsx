import { useId } from 'react'
import type { MetricsRange } from '@/api/api.gen'
import { metricsRanges } from '@/lib/metrics'

// How far back a page's charts go, as radio buttons, so arrow keys move through the ranges
export function RangePicker({ value, onChange }: { value: MetricsRange; onChange: (range: MetricsRange) => void }) {
  const name = useId()
  return (
    <fieldset className="flex flex-wrap items-center gap-2">
      <legend className="float-start me-1 text-sm text-muted-foreground">Last</legend>
      <div className="flex flex-wrap rounded-md border p-0.5">
        {metricsRanges.map((r) => (
          <label
            key={r.value}
            className="cursor-pointer rounded-sm px-2 py-0.5 text-sm text-muted-foreground hover:text-foreground has-checked:bg-foreground has-checked:text-background has-focus-visible:ring-3 has-focus-visible:ring-ring"
          >
            <input
              type="radio"
              name={name}
              value={r.value}
              checked={value === r.value}
              onChange={() => onChange(r.value)}
              className="sr-only"
            />
            {r.label}
          </label>
        ))}
      </div>
    </fieldset>
  )
}
