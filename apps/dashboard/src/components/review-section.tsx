import { Fragment, type ReactNode } from 'react'
import { Button } from '@/components/ui/button'

// Identifiers like addresses and networks, which may need to break anywhere
export const Mono = ({ children }: { children: ReactNode }) => (
  <span className="font-mono text-[0.8125rem] wrap-anywhere">{children}</span>
)

// One part of a review step: what an earlier step holds, with Edit to go back to it
export function ReviewSection({
  title,
  rows,
  empty,
  onEdit,
}: {
  title: string
  rows: { term: string; value: ReactNode }[]
  // Shown instead of the list when there are no rows
  empty?: ReactNode
  onEdit: () => void
}) {
  return (
    <section aria-label={title} className="rounded-lg border">
      <div className="flex items-center justify-between gap-2 border-b py-1.5 ps-4 pe-2">
        <h3 className="text-sm font-medium">{title}</h3>
        <Button type="button" variant="ghost" size="sm" onClick={onEdit}>
          Edit<span className="sr-only"> {title.toLowerCase()} settings</span>
        </Button>
      </div>
      {rows.length === 0 ? (
        <p className="px-4 py-3 text-sm text-muted-foreground">{empty}</p>
      ) : (
        <dl className="grid grid-cols-[minmax(0,10rem)_minmax(0,1fr)] gap-x-4 gap-y-2 px-4 py-3 text-sm">
          {/* By position, since terms like worker names can repeat until the server rejects them */}
          {rows.map(({ term, value }, i) => (
            <Fragment key={i}>
              <dt className="text-muted-foreground">{term}</dt>
              <dd>{value}</dd>
            </Fragment>
          ))}
        </dl>
      )}
    </section>
  )
}
