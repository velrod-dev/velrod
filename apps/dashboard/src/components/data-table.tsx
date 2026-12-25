import { ArrowUpIcon } from 'lucide-react'
import { useId, type ComponentProps, type ReactNode } from 'react'
import { TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { cn } from '@/lib/utils'
import { focusRing } from '@/lib/styles'

// The band's color behind the sticky header, so partly covered pixels at fractional column edges don't show as seams
const headerBand =
  'bg-[linear-gradient(var(--table-header),var(--table-header))] bg-size-[100%_2.5rem] bg-no-repeat @max-xl:bg-none'

// A scrollable table with a sticky header. Below 36rem of its own width, rows become cards and each cell shows its
// column name, so every DataTableCell needs a label. One that's always short takes max-h-none, to show whole.
export function DataTable({ caption, className, children }: { caption: string; className?: string; children: ReactNode }) {
  const captionId = useId()

  // The query container wraps the region, so the region's own background can follow the layout
  return (
    <div className="@container">
      {/* A focusable, named region so keyboard users can scroll the table */}
      <div
        tabIndex={0}
        role="region"
        aria-labelledby={captionId}
        // Positioned, so visually hidden text inside scrolls with the table rather than widening the page
        className={cn('relative max-h-[min(32rem,80vh)] overflow-auto rounded-lg border', focusRing, headerBand, className)}
      >
        <table className="w-full text-sm @max-xl:block">
          <caption id={captionId} className="sr-only">
            {caption}
          </caption>
          {children}
        </table>
      </div>
    </div>
  )
}

export function DataTableHeader({ className, ...props }: ComponentProps<typeof TableHeader>) {
  return <TableHeader className={cn('sticky top-0 z-10 @max-xl:hidden', className)} {...props} />
}

export type SortDirection = 'ascending' | 'descending'

// A column's header that sorts the table by it. Its aria-sort says how the table is sorted, alone among the headers,
// and its arrow shows it; the button keeps the column's name, so it reads the same sorted or not.
export function SortableHead({
  sorted,
  onSort,
  className,
  children,
}: {
  sorted?: SortDirection
  onSort: () => void
  className?: string
  children: ReactNode
}) {
  return (
    <TableHead scope="col" aria-sort={sorted} className={cn('group p-0', className)}>
      <button
        type="button"
        aria-description="Sortable"
        onClick={onSort}
        className={cn(focusRing, 'flex h-10 w-full items-center gap-1 px-2 text-start hover:text-foreground focus-visible:ring-inset')}
      >
        {children}
        <ArrowUpIcon
          aria-hidden="true"
          className="size-3.5 shrink-0 opacity-0 group-aria-[sort=ascending]:opacity-100 group-aria-[sort=descending]:rotate-180 group-aria-[sort=descending]:opacity-100 motion-safe:transition-[rotate]"
        />
      </button>
    </TableHead>
  )
}

export function DataTableBody({ className, ...props }: ComponentProps<typeof TableBody>) {
  return <TableBody className={cn('@max-xl:block', className)} {...props} />
}

export function DataTableRow({ className, ...props }: ComponentProps<typeof TableRow>) {
  return <TableRow className={cn('@max-xl:block @max-xl:px-4 @max-xl:py-3', className)} {...props} />
}

// The first cell of a row, naming it; a card's title when stacked, which wraps a long name rather than overflow
export function DataTableRowHeader({ className, ...props }: ComponentProps<typeof TableHead>) {
  return (
    <TableHead
      scope="row"
      className={cn('px-4 @max-xl:block @max-xl:h-auto @max-xl:px-0 @max-xl:pb-1 @max-xl:whitespace-normal @max-xl:wrap-anywhere', className)}
      {...props}
    />
  )
}

export function DataTableCell({ label, className, ...props }: ComponentProps<typeof TableCell> & { label: string }) {
  return (
    <TableCell
      data-label={label}
      className={cn(
        // Stacked, a value wraps beside its label rather than run past the card's edge
        '@max-xl:flex @max-xl:justify-between @max-xl:gap-4 @max-xl:px-0 @max-xl:py-1 @max-xl:text-end @max-xl:whitespace-normal @max-xl:wrap-anywhere @max-xl:before:shrink-0 @max-xl:before:text-start @max-xl:before:font-medium @max-xl:before:text-muted-foreground @max-xl:before:content-[attr(data-label)]',
        className,
      )}
      {...props}
    />
  )
}
