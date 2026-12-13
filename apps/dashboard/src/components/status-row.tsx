import { useCallback, useState, type CSSProperties, type ReactNode, type Ref } from 'react'
import { Fold } from '@/components/fold'

/**
 * A row of a page: a fold with its one-line summary, an icon and a title, and the buttons for what can start, pinned
 * beside the summary so what's folded under it uses the full width; on phones, they sit in a row below it. The summary
 * keeps clear of the buttons by their measured width, however long their labels. An error shows under it all.
 */
export function StatusRow({
  label,
  icon,
  title,
  open,
  onOpenChange,
  summaryRef,
  actions,
  error,
  children,
}: {
  label: string
  // Without one, the title is the summary as given
  icon?: ReactNode
  title: ReactNode
  // Left out, the row folds on its own and starts closed
  open?: boolean
  onOpenChange?: (open: boolean) => void
  summaryRef?: Ref<HTMLElement>
  actions?: ReactNode
  error?: ReactNode
  children: ReactNode
}) {
  const [actionsWidth, setActionsWidth] = useState(0)
  const measure = useCallback((el: HTMLDivElement | null) => {
    if (!el) return
    const observer = new ResizeObserver(() => setActionsWidth(el.offsetWidth))
    observer.observe(el)
    return () => observer.disconnect()
  }, [])

  // The buttons and any error stay outside the fold, so folding never hides them
  return (
    <div className="relative shrink-0 border-b" style={{ '--actions-width': `${actionsWidth}px` } as CSSProperties}>
      <h2 className="sr-only">{label}</h2>
      <Fold
        label={label}
        summary={
          icon ? (
            <span className="flex min-w-0 items-start gap-1.5">
              <span className="mt-0.5 shrink-0">{icon}</span>
              {title}
            </span>
          ) : (
            title
          )
        }
        open={open}
        onOpenChange={onOpenChange}
        summaryRef={summaryRef}
        // Room beside the summary for the buttons, while there are some to show
        summaryClassName={actionsWidth > 0 ? 'sm:pr-[calc(var(--actions-width)+1.5rem)]' : undefined}
      >
        {children}
      </Fold>
      {actions ? (
        // Hidden when every action is one the person's role doesn't allow, which renders nothing
        <div ref={measure} className="flex gap-2 px-4 pb-3 empty:hidden sm:absolute sm:top-1 sm:right-4 sm:p-0">
          {actions}
        </div>
      ) : null}
      {error ? <div className="px-4 pb-3">{error}</div> : null}
    </div>
  )
}
