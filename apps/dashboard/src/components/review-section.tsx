import type { ReactNode } from 'react'
import { Button } from '@/components/ui/button'

// Identifiers like addresses and networks, which may need to break anywhere
export const Mono = ({ children }: { children: ReactNode }) => (
  <span className="font-mono text-[0.8125rem] wrap-anywhere">{children}</span>
)

// One part of a review step: what an earlier step holds, with Edit to go back to it when it can be changed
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
  onEdit?: () => void
}) {
  return (
    <section aria-label={title} className="@container rounded-lg border">
      <div className="flex items-center justify-between gap-2 border-b py-1.5 ps-4 pe-2">
        <h3 className="text-sm font-medium">{title}</h3>
        {onEdit ? (
          <Button type="button" variant="ghost" size="sm" onClick={onEdit}>
            Edit<span className="sr-only"> {title.toLowerCase()} settings</span>
          </Button>
        ) : null}
      </div>
      {rows.length === 0 ? (
        <p className="px-4 py-3 text-sm text-muted-foreground">{empty}</p>
      ) : (
        // Narrower than 24rem, each term goes above its value, which would otherwise break mid-word beside it
        <dl className="flex flex-col gap-2 px-4 py-3 text-sm @max-sm:gap-3">
          {/* By position, since terms like worker names can repeat until the server rejects them */}
          {rows.map(({ term, value }, i) => (
            <div
              key={i}
              className="grid grid-cols-[minmax(0,10rem)_minmax(0,1fr)] gap-x-4 @max-sm:grid-cols-1 @max-sm:gap-y-0.5"
            >
              <dt className="text-muted-foreground">{term}</dt>
              <dd>{value}</dd>
            </div>
          ))}
        </dl>
      )}
    </section>
  )
}
