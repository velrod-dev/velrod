import { Link, Outlet, createFileRoute } from '@tanstack/react-router'
import { PlusIcon, ServerIcon } from 'lucide-react'
import { useEffect, useRef, type RefObject } from 'react'
import { getListNodesSuspenseQueryOptions, useListNodesSuspense, type Node, type NodeRole } from '@/api/api.gen'
import { LoadError } from '@/components/load-error'
import { buttonVariants } from '@/components/ui/button'
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from '@/components/ui/empty'
import { TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'

export const Route = createFileRoute('/nodes')({
  staticData: { title: 'Nodes' },
  head: () => ({ meta: [{ title: 'Nodes | Velrod' }] }),
  // Set after adding a node, to confirm it on the list
  validateSearch: (search: Record<string, unknown>): { added?: string } => ({
    added: typeof search.added === 'string' ? search.added : undefined,
  }),
  loader: ({ context }) =>
    context.queryClient.query({ ...getListNodesSuspenseQueryOptions(), staleTime: 'static' }),
  errorComponent: ({ error }) => <LoadError title="Couldn't load the nodes." error={error} />,
  component: NodesPage,
})

const roleLabels: Record<NodeRole, string> = { 'control-plane': 'Control plane', worker: 'Worker' }

const addedFormat = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' })

// The band's color behind the sticky header, so partly covered pixels at fractional column edges don't show as seams
const headerBand =
  'bg-[linear-gradient(var(--table-header),var(--table-header))] bg-size-[100%_2.5rem] bg-no-repeat @max-xl:bg-none'

// Below 36rem of table width, rows become cards and each cell shows its column name
const stackedCell =
  '@max-xl:flex @max-xl:justify-between @max-xl:gap-4 @max-xl:px-0 @max-xl:py-1 @max-xl:before:font-medium @max-xl:before:text-muted-foreground @max-xl:before:content-[attr(data-label)]'

function NodesPage() {
  const { data: nodes } = useListNodesSuspense({ query: { select: (res) => res.data.items } })
  const { added } = Route.useSearch()
  const statusRef = useRef<HTMLParagraphElement>(null)

  // A live region that appears with text already in it isn't announced reliably, so fill it in after
  useEffect(() => {
    if (statusRef.current) statusRef.current.textContent = added ? `Added ${added}.` : ''
  }, [added])

  // The add node dialog renders in the Outlet. It sits outside both branches, so the first node
  // switching the empty state to the table doesn't remount (and reopen) the dialog.
  return (
    <>
      {nodes.length === 0 ? <EmptyNodes /> : <NodeList nodes={nodes} statusRef={statusRef} />}
      <Outlet />
    </>
  )
}

function EmptyNodes() {
  return (
    <Empty className="border border-dashed">
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <ServerIcon aria-hidden="true" />
        </EmptyMedia>
        <EmptyTitle>
          <h2>No nodes yet</h2>
        </EmptyTitle>
        <EmptyDescription>
          Nodes belong to clusters: a cluster's control plane and workers are added when you create it,
          and more workers can join it here. Velrod reaches every node over SSH.
        </EmptyDescription>
      </EmptyHeader>
      <EmptyContent>
        <Link to="/nodes/new" resetScroll={false} className={buttonVariants()}>
          Add node
        </Link>
      </EmptyContent>
    </Empty>
  )
}

function NodeList({
  nodes,
  statusRef,
}: {
  nodes: Node[]
  statusRef: RefObject<HTMLParagraphElement | null>
}) {
  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-center gap-4">
        {/* Kept in the page so it can announce; visually hidden while empty so it takes no space */}
        <p ref={statusRef} role="status" className="text-sm empty:sr-only" />
        <Link to="/nodes/new" resetScroll={false} className={buttonVariants({ className: 'ms-auto' })}>
          <PlusIcon aria-hidden="true" />
          Add node
        </Link>
      </div>

      {/* The query container wraps the region, so the region's own background can follow the layout */}
      <div className="@container">
        {/* A focusable, named region so keyboard users can scroll the table */}
        <div
          tabIndex={0}
          role="region"
          aria-labelledby="nodes-caption"
          className={`max-h-[min(32rem,80vh)] overflow-auto rounded-lg border focus-visible:ring-3 focus-visible:ring-ring/50 focus-visible:outline-none ${headerBand}`}
        >
          <table className="w-full text-sm @max-xl:block">
            <caption id="nodes-caption" className="sr-only">
              Nodes
            </caption>
            <TableHeader className="sticky top-0 z-10 @max-xl:hidden">
              <TableRow>
                <TableHead scope="col" className="px-4">Name</TableHead>
                <TableHead scope="col">Cluster</TableHead>
                <TableHead scope="col">Role</TableHead>
                <TableHead scope="col">Address</TableHead>
                <TableHead scope="col">SSH port</TableHead>
                <TableHead scope="col">SSH user</TableHead>
                <TableHead scope="col" className="px-4">Added</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody className="@max-xl:block">
              {nodes.map((node) => (
                <TableRow key={node.id} className="@max-xl:block @max-xl:px-4 @max-xl:py-3">
                  <TableHead scope="row" className="px-4 @max-xl:block @max-xl:h-auto @max-xl:px-0 @max-xl:pb-1">
                    {node.name}
                  </TableHead>
                  <TableCell data-label="Cluster" className={stackedCell}>
                    {node.clusterName}
                  </TableCell>
                  <TableCell data-label="Role" className={stackedCell}>
                    {roleLabels[node.role]}
                  </TableCell>
                  <TableCell data-label="Address" className={stackedCell}>
                    <span className="font-mono">{node.address}</span>
                  </TableCell>
                  <TableCell data-label="SSH port" className={`tabular-nums ${stackedCell}`}>
                    {node.sshPort}
                  </TableCell>
                  <TableCell data-label="SSH user" className={stackedCell}>
                    <span className="font-mono">{node.sshUser}</span>
                  </TableCell>
                  <TableCell data-label="Added" className={`px-4 ${stackedCell}`}>
                    <time dateTime={node.createdAt}>{addedFormat.format(new Date(node.createdAt))}</time>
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
