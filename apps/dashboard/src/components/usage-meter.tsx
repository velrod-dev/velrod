import type { ReactNode } from 'react'
import { cn } from '@/lib/utils'

// A share of a whole as a short bar, for scanning down a list, beside the words that say it, so the bar is hidden from
// assistive technology. Its track is a lighter step of its fill, which turns to the warning color when it's nearly full.
export function UsageMeter({ share, warning = false, children }: { share: number; warning?: boolean; children: ReactNode }) {
  return (
    // As a card, the value wraps beside its label rather than run past the edge
    <span className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 @max-xl:justify-end">
      <span aria-hidden="true" className={cn('h-1.5 w-16 shrink-0 overflow-hidden rounded-full', warning ? 'bg-warning/20' : 'bg-chart-1/20')}>
        <span className={cn('block h-full rounded-full', warning ? 'bg-warning' : 'bg-chart-1')} style={{ width: `${Math.min(share, 1) * 100}%` }} />
      </span>
      {children}
    </span>
  )
}
