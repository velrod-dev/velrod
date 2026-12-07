import { Link, createFileRoute } from '@tanstack/react-router'
import { LoaderCircleIcon, PlusIcon, ServerIcon } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { getListClustersSuspenseQueryOptions, useListClustersSuspense, type Cluster } from '@/api/api.gen'
import {
  DataTable,
  DataTableBody,
  DataTableCell,
  DataTableHeader,
  DataTableRow,
  DataTableRowHeader,
} from '@/components/data-table'
import { LoadError } from '@/components/load-error'
import { NodeStatusLabel } from '@/components/node-status'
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
import { clusterSummary } from '@/lib/clusters'
import { busyStatuses, roleLabels } from '@/lib/nodes'

export const Route = createFileRoute('/nodes/')({
  staticData: { title: 'Nodes' },
  head: () => ({ meta: [{ title: 'Nodes | Velrod' }] }),
  // Set after adding a node, to confirm it on the list
  validateSearch: (search: Record<string, unknown>): { added?: string } => ({
    added: typeof search.added === 'string' ? search.added : undefined,
  }),
  // The clusters come with their nodes, and with what each runs, which heads its group
  loader: ({ context }) =>
    context.queryClient.query({ ...getListClustersSuspenseQueryOptions(), staleTime: 'static' }),
  errorComponent: ({ error }) => <LoadError title="Couldn't load the nodes." error={error} />,
  component: NodesPage,
})

const addedFormat = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' })

// How often the list asks again while something runs: a cluster being deleted, or a node being checked, set up or rolled back
const busyPoll = 3000

const busy = (cluster: Cluster) => cluster.deleting || cluster.nodes.some((node) => busyStatuses.has(node.status))

function NodesPage() {
  const { data: clusters } = useListClustersSuspense({
    query: {
      select: (res) => res.data.items,
      refetchInterval: (query) => (query.state.data?.data.items.some(busy) ? busyPoll : false),
    },
  })
  // Every cluster has a control plane, so no clusters means no nodes
  return clusters.length === 0 ? <EmptyNodes /> : <NodeGroups clusters={clusters} />
}

// A live region that appears with text already in it isn't announced reliably, so it fills in after mounting. The
// notice leaves the URL once shown, so reloading the page doesn't say it again.
function AddedStatus() {
  const { added } = Route.useSearch()
  const navigate = Route.useNavigate()
  const [message] = useState(added ? `Added ${added}.` : '')
  const ref = useRef<HTMLParagraphElement>(null)
  useEffect(() => {
    if (ref.current) ref.current.textContent = message
  }, [message])
  useEffect(() => {
    if (added) void navigate({ search: {}, replace: true })
  }, [added, navigate])
  // Visually hidden while empty so it takes no space
  return <p ref={ref} role="status" className="text-sm empty:sr-only" />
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
          Nodes belong to clusters. Create a cluster with its control plane and workers, or connect one you
          already run, from the Clusters page; more workers can then join it here. Velrod reaches every node
          over SSH.
        </EmptyDescription>
      </EmptyHeader>
      <EmptyContent>
        <Link to="/clusters" className={buttonVariants()}>
          Go to clusters
        </Link>
      </EmptyContent>
    </Empty>
  )
}

// One group per cluster, oldest first, as the API lists them; a node is added from the group of the cluster it joins
function NodeGroups({ clusters }: { clusters: Cluster[] }) {
  return (
    <div className="flex flex-col gap-4">
      <AddedStatus />
      <div className="flex flex-col gap-8">
        {clusters.map((cluster) => (
          <ClusterNodes key={cluster.id} cluster={cluster} />
        ))}
      </div>
    </div>
  )
}

// A cluster's nodes, control planes first, under its name and what it runs
function ClusterNodes({ cluster }: { cluster: Cluster }) {
  return (
    <section className="flex flex-col gap-3">
      <div className="flex flex-wrap items-end gap-x-4 gap-y-2">
        <div className="flex min-w-0 flex-col gap-0.5">
          <h2 className="text-sm font-medium">
            <Link
              to="/clusters/$clusterId"
              params={{ clusterId: cluster.id }}
              className="rounded-sm underline-offset-4 outline-hidden hover:underline focus-visible:ring-3 focus-visible:ring-ring/50"
            >
              {cluster.name}
            </Link>
            {cluster.deleting ? (
              <span className="ms-2 inline-flex items-center gap-1 text-xs font-normal text-muted-foreground">
                <LoaderCircleIcon aria-hidden="true" className="size-3.5 motion-safe:animate-spin" />
                Deleting
              </span>
            ) : null}
          </h2>
          <p className="text-sm text-muted-foreground">{clusterSummary(cluster)}</p>
        </div>
        {/* The cluster is chosen already, so the form opens on the node's own step */}
        {cluster.deleting ? null : (
          <Link
            to="/nodes/new"
            search={{ clusterId: cluster.id, step: 'node' }}
            className={buttonVariants({ variant: 'outline', size: 'sm', className: 'ms-auto' })}
          >
            <PlusIcon aria-hidden="true" />
            Add node<span className="sr-only"> to {cluster.name}</span>
          </Link>
        )}
      </div>

      {/* Set widths, so the columns line up from one cluster's table to the next */}
      <DataTable caption={`Nodes of ${cluster.name}`}>
        <DataTableHeader>
          <TableRow>
            <TableHead scope="col" className="w-[19%] px-4">Name</TableHead>
            <TableHead scope="col" className="w-[13%]">Role</TableHead>
            <TableHead scope="col" className="w-[15%]">Status</TableHead>
            <TableHead scope="col" className="w-[15%]">Address</TableHead>
            <TableHead scope="col" className="w-[9%]">SSH port</TableHead>
            <TableHead scope="col" className="w-[11%]">SSH user</TableHead>
            <TableHead scope="col" className="px-4">Added</TableHead>
          </TableRow>
        </DataTableHeader>
        <DataTableBody>
          {cluster.nodes.map((node) => (
            <DataTableRow key={node.id}>
              <DataTableRowHeader>
                <Link
                  to="/nodes/$nodeId"
                  params={{ nodeId: node.id }}
                  className="rounded-sm underline-offset-4 outline-hidden hover:underline focus-visible:ring-3 focus-visible:ring-ring/50"
                >
                  {node.name}
                </Link>
              </DataTableRowHeader>
              <DataTableCell label="Role">{roleLabels[node.role]}</DataTableCell>
              <DataTableCell label="Status">
                <NodeStatusLabel status={node.status} />
              </DataTableCell>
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
    </section>
  )
}
