import { XIcon } from 'lucide-react'
import { Suspense, useEffect, useRef, type KeyboardEvent, type ReactNode } from 'react'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'

/**
 * A panel docked beside the canvas rather than over it, so the canvas stays in reach. Its heading takes focus as it
 * opens, and again for each subject, as a page's would. Close, or Esc outside a field, closes it.
 */
export function DockedPanel({
  title,
  subject,
  icon,
  detail,
  nav,
  onClose,
  className,
  children,
}: {
  title: string
  // What it's about, when it can change while it's open
  subject?: string
  icon?: ReactNode
  detail?: ReactNode
  nav?: ReactNode
  onClose: () => void
  className?: string
  children: ReactNode
}) {
  const headingRef = useRef<HTMLHeadingElement>(null)
  useEffect(() => {
    headingRef.current?.focus()
  }, [subject])
  const onKeyDown = (e: KeyboardEvent) => {
    const target = e.target as Element
    // Esc in a field undoes what's typed, and in a dialog closes it, so neither closes the panel
    if (e.key !== 'Escape' || e.defaultPrevented || target.closest('dialog, input, textarea, select')) return
    onClose()
  }
  return (
    <aside
      aria-labelledby="panel-heading"
      onKeyDown={onKeyDown}
      className={cn('relative z-10 flex min-h-0 w-full flex-col overflow-y-auto overscroll-contain border-s bg-background lg:shrink-0', className)}
    >
      <div className={cn('sticky top-0 z-20 shrink-0 bg-background', !nav && 'border-b')}>
        <div className="flex items-start gap-2 px-4 pt-3 pb-2">
          {icon}
          <div className="flex min-w-0 flex-1 flex-col gap-1">
            <h2 id="panel-heading" ref={headingRef} tabIndex={-1} className="text-[0.9375rem] font-medium wrap-anywhere outline-none">
              {title}
            </h2>
            {detail}
          </div>
          <Button type="button" variant="ghost" size="icon-sm" onClick={onClose} className="-me-1.5 pointer-coarse:size-10">
            <XIcon aria-hidden="true" />
            <span className="sr-only">Close {title}</span>
          </Button>
        </div>
        {nav}
      </div>
      {/* What loads waits in here, so the panel takes its place at once and the canvas fits its cards beside it */}
      <Suspense fallback={<p className="px-4 py-3 text-sm text-muted-foreground">Loading…</p>}>{children}</Suspense>
    </aside>
  )
}
