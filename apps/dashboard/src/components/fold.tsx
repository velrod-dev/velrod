import { ChevronRightIcon } from 'lucide-react'
import type { ReactNode, Ref } from 'react'
import { cn } from '@/lib/utils'

// A row that folds open below its one-line summary: a label, then what it holds in brief
export function Fold({
  label,
  summary,
  open,
  onOpenChange,
  summaryRef,
  summaryClassName,
  children,
}: {
  label: string
  summary: ReactNode
  // Left out, the row folds on its own and starts closed
  open?: boolean
  onOpenChange?: (open: boolean) => void
  summaryRef?: Ref<HTMLElement>
  summaryClassName?: string
  children: ReactNode
}) {
  return (
    <details open={open} onToggle={(e) => onOpenChange?.(e.currentTarget.open)} className="group">
      <summary
        ref={summaryRef}
        className={cn(
          'flex cursor-pointer list-none items-start gap-1.5 px-4 py-2 text-sm outline-none focus-visible:outline-hidden focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset [&::-webkit-details-marker]:hidden',
          summaryClassName,
        )}
      >
        <ChevronRightIcon
          aria-hidden="true"
          className="mt-0.5 size-4 shrink-0 text-muted-foreground group-open:rotate-90 motion-safe:transition-[rotate]"
        />
        <span className="shrink-0 font-medium">{label}</span>
        {summary}
      </summary>
      {/* Lined up with the label, past the chevron */}
      <div className="pe-4 pb-3 ps-[2.375rem]">{children}</div>
    </details>
  )
}
