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
  children,
}: {
  title: string
  // What it's about, when it can change while it's open
  subject?: string
  icon?: ReactNode
  detail?: ReactNode
  nav?: ReactNode
  onClose: () => void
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
      // Wide enough for settings beside their sections, with a card's width of canvas left at least. What's scrolled to stays
      // clear of what sticks at its top, and of a form's buttons at its bottom
      className="relative z-10 flex min-h-0 w-full scroll-pt-32 scroll-pb-20 flex-col overflow-y-auto overscroll-contain border-s bg-background lg:w-[min(56rem,70%)] lg:shrink-0"
    >
      <div className={cn('sticky top-0 z-20 shrink-0 bg-background', !nav && 'border-b')}>
        <div className="flex items-start gap-2 px-4 pt-3 pb-2">
          <div className="flex min-w-0 flex-1 flex-col gap-1">
            <div className="flex items-start gap-2">
              {icon}
              <h2 id="panel-heading" ref={headingRef} tabIndex={-1} className="min-w-0 text-[0.9375rem] font-medium wrap-anywhere outline-none">
                {title}
              </h2>
            </div>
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
