import type { MetricsRange } from '@/api/api.gen'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { rangeWords } from '@/lib/metrics'

/** How far back a page's charts go, of the ranges there are for them. */
export function RangePicker<R extends MetricsRange>({
  value,
  ranges,
  onChange,
}: {
  value: R
  ranges: readonly R[]
  onChange: (range: R) => void
}) {
  return (
    <NativeSelect aria-label="Time range" value={value} onChange={(e) => onChange(e.currentTarget.value as R)}>
      {ranges.map((r) => (
        <NativeSelectOption key={r} value={r}>
          Last {rangeWords[r]}
        </NativeSelectOption>
      ))}
    </NativeSelect>
  )
}
