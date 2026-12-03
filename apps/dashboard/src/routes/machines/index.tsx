import { useQueryErrorResetBoundary } from '@tanstack/react-query'
import { Link, createFileRoute, useRouter, type ErrorComponentProps } from '@tanstack/react-router'
import { PlusIcon, RotateCwIcon, ServerIcon } from 'lucide-react'
import { useEffect, useRef } from 'react'
import { getListMachinesSuspenseQueryOptions, useListMachinesSuspense } from '@/api/api.gen'
import { Button, buttonVariants } from '@/components/ui/button'
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from '@/components/ui/empty'
import { TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'

export const Route = createFileRoute('/machines/')({
  staticData: { title: 'Machines' },
  head: () => ({ meta: [{ title: 'Machines | Velrod' }] }),
  // Set after adding a machine, to confirm it on the list
  validateSearch: (search: Record<string, unknown>): { added?: string } => ({
    added: typeof search.added === 'string' ? search.added : undefined,
  }),
  loader: ({ context }) =>
    context.queryClient.query({ ...getListMachinesSuspenseQueryOptions(), staleTime: 'static' }),
  errorComponent: MachinesError,
  component: MachinesPage,
})

const addedFormat = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' })

// The band's color behind the sticky header, so partly covered pixels at fractional column edges don't show as seams
const headerBand =
  'bg-[linear-gradient(var(--table-header),var(--table-header))] bg-size-[100%_2.5rem] bg-no-repeat @max-xl:bg-none'

// Below 36rem of table width, rows become cards and each cell shows its column name
const stackedCell =
  '@max-xl:flex @max-xl:justify-between @max-xl:gap-4 @max-xl:px-0 @max-xl:py-1 @max-xl:before:font-medium @max-xl:before:text-muted-foreground @max-xl:before:content-[attr(data-label)]'

function MachinesPage() {
  const { data: machines } = useListMachinesSuspense({ query: { select: (res) => res.data.items } })
  const { added } = Route.useSearch()
  const statusRef = useRef<HTMLParagraphElement>(null)

  // A live region that appears with text already in it isn't announced reliably, so fill it in after
  useEffect(() => {
    if (statusRef.current) statusRef.current.textContent = added ? `Added ${added}.` : ''
  }, [added])

  if (machines.length === 0) {
    return (
      <Empty className="border border-dashed">
        <EmptyHeader>
          <EmptyMedia variant="icon">
            <ServerIcon aria-hidden="true" />
          </EmptyMedia>
          <EmptyTitle>
            <h2>No machines yet</h2>
          </EmptyTitle>
          <EmptyDescription>
            Add the machines Velrod will turn into cluster nodes. Velrod reaches them over SSH.
          </EmptyDescription>
        </EmptyHeader>
        <EmptyContent>
          <Link to="/machines/new" className={buttonVariants()}>
            Add machine
          </Link>
        </EmptyContent>
      </Empty>
    )
  }

  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-center gap-4">
        {/* Kept in the page so it can announce; visually hidden while empty so it takes no space */}
        <p ref={statusRef} role="status" className="text-sm empty:sr-only" />
        <Link to="/machines/new" className={buttonVariants({ className: 'ms-auto' })}>
          <PlusIcon aria-hidden="true" />
          Add machine
        </Link>
      </div>

      {/* The query container wraps the region, so the region's own background can follow the layout */}
      <div className="@container">
        {/* A focusable, named region so keyboard users can scroll the table */}
        <div
          tabIndex={0}
          role="region"
          aria-labelledby="machines-caption"
          className={`max-h-[min(32rem,80vh)] overflow-auto rounded-lg border focus-visible:ring-3 focus-visible:ring-ring/50 focus-visible:outline-none ${headerBand}`}
        >
          <table className="w-full text-sm @max-xl:block">
            <caption id="machines-caption" className="sr-only">
              Machines
            </caption>
            <TableHeader className="sticky top-0 z-10 @max-xl:hidden">
              <TableRow>
                <TableHead scope="col" className="px-4">Name</TableHead>
                <TableHead scope="col">Address</TableHead>
                <TableHead scope="col">SSH port</TableHead>
                <TableHead scope="col">SSH user</TableHead>
                <TableHead scope="col" className="px-4">Added</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody className="@max-xl:block">
              {machines.map((m) => (
                <TableRow key={m.id} className="@max-xl:block @max-xl:px-4 @max-xl:py-3">
                  <TableHead scope="row" className="px-4 @max-xl:block @max-xl:h-auto @max-xl:px-0 @max-xl:pb-1">
                    {m.name}
                  </TableHead>
                  <TableCell data-label="Address" className={stackedCell}>
                    <span className="font-mono">{m.address}</span>
                  </TableCell>
                  <TableCell data-label="SSH port" className={`tabular-nums ${stackedCell}`}>
                    {m.sshPort}
                  </TableCell>
                  <TableCell data-label="SSH user" className={stackedCell}>
                    <span className="font-mono">{m.sshUser}</span>
                  </TableCell>
                  <TableCell data-label="Added" className={`px-4 ${stackedCell}`}>
                    <time dateTime={m.createdAt}>{addedFormat.format(new Date(m.createdAt))}</time>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </table>
        </div>
      </div>
    </div>
  )
}

function MachinesError({ error }: ErrorComponentProps) {
  const router = useRouter()
  const queryErrorResetBoundary = useQueryErrorResetBoundary()

  // Let the failed query run again when the route retries
  useEffect(() => {
    queryErrorResetBoundary.reset()
  }, [queryErrorResetBoundary])

  return (
    <div role="alert" className="flex max-w-2xl flex-col items-start gap-3 rounded-lg border border-destructive/40 p-4">
      <p className="font-medium">Couldn't load the machines.</p>
      <p className="text-sm text-muted-foreground">Check that the Velrod API is running, then try again.</p>
      <p className="text-sm text-muted-foreground">
        Details: {error instanceof Error ? error.message : String(error)}
      </p>
      <Button variant="outline" onClick={() => router.invalidate()}>
        <RotateCwIcon aria-hidden="true" />
        Try again
      </Button>
    </div>
  )
}
