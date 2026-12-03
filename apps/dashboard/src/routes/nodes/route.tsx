import { Link, Outlet, createFileRoute } from '@tanstack/react-router'
import { PlusIcon, ServerIcon } from 'lucide-react'
import { useEffect, useRef, type RefObject } from 'react'
import { getListNodesSuspenseQueryOptions, useListNodesSuspense, type Node, type NodeRole } from '@/api/api.gen'
import {
  DataTable,
  DataTableBody,
  DataTableCell,
  DataTableHeader,
  DataTableRow,
  DataTableRowHeader,
} from '@/components/data-table'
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
import { TableHead, TableRow } from '@/components/ui/table'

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

      <DataTable caption="Nodes">
        <DataTableHeader>
          <TableRow>
            <TableHead scope="col" className="px-4">Name</TableHead>
            <TableHead scope="col">Cluster</TableHead>
            <TableHead scope="col">Role</TableHead>
            <TableHead scope="col">Address</TableHead>
            <TableHead scope="col">SSH port</TableHead>
            <TableHead scope="col">SSH user</TableHead>
            <TableHead scope="col" className="px-4">Added</TableHead>
          </TableRow>
        </DataTableHeader>
        <DataTableBody>
          {nodes.map((node) => (
            <DataTableRow key={node.id}>
              <DataTableRowHeader>{node.name}</DataTableRowHeader>
              <DataTableCell label="Cluster">{node.clusterName}</DataTableCell>
              <DataTableCell label="Role">{roleLabels[node.role]}</DataTableCell>
              <DataTableCell label="Address">
                <span className="font-mono">{node.address}</span>
              </DataTableCell>
              <DataTableCell label="SSH port" className="tabular-nums">
                {node.sshPort}
              </DataTableCell>
              <DataTableCell label="SSH user">
                <span className="font-mono">{node.sshUser}</span>
              </DataTableCell>
              <DataTableCell label="Added" className="px-4">
                <time dateTime={node.createdAt}>{addedFormat.format(new Date(node.createdAt))}</time>
              </DataTableCell>
            </DataTableRow>
          ))}
        </DataTableBody>
      </DataTable>
    </div>
  )
}
