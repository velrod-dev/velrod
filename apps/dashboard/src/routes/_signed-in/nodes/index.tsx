import { Link, createFileRoute } from '@tanstack/react-router'
import { LoaderCircleIcon, PlusIcon, ServerIcon } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { getListClustersSuspenseQueryOptions, useListClustersSuspense, type Cluster } from '@/api/api.gen'
import { successData } from '@/api/fetch'
import {
  DataTable,
  DataTableBody,
  DataTableCell,
  DataTableHeader,
  DataTableRow,
  DataTableRowHeader,
} from '@/components/data-table'
import { LoadError } from '@/components/load-error'
import { NodeLink } from '@/components/node-links'
import { NodeStatusLabel } from '@/components/node-status'
import { NodeMenu, type RemovalHandlers } from '@/components/remove-node'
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
import { useAllowed } from '@/hooks/use-allowed'
import { clusterSummary } from '@/lib/clusters'
import { busyStatuses, roleLabels } from '@/lib/nodes'

export const Route = createFileRoute('/_signed-in/nodes/')({
  staticData: { title: 'Nodes' },
  head: () => ({ meta: [{ title: 'Nodes | Velrod' }] }),
  // Set after adding a node, or when its page sees it removed, to confirm it on the list
  validateSearch: (search: Record<string, unknown>): { added?: string; removed?: string } => ({
    added: typeof search.added === 'string' ? search.added : undefined,
    removed: typeof search.removed === 'string' ? search.removed : undefined,
  }),
  // The clusters come with their nodes, and with what each runs, which heads its group
  loader: ({ context }) =>
    context.queryClient.query({ ...getListClustersSuspenseQueryOptions(), staleTime: 'static' }),
  errorComponent: ({ error }) => <LoadError title="Couldn't load the nodes." error={error} />,
  component: NodesPage,
})

const addedFormat = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' })

// How often the list asks again while something runs: a cluster being deleted, or a node being checked, set up, rolled
// back or removed
const busyPoll = 3000

const busy = (cluster: Cluster) => cluster.deleting || cluster.nodes.some((node) => busyStatuses.has(node.status))

const removingNodes = (clusters: Cluster[]) =>
  new Map(clusters.flatMap((c) => c.nodes.filter((n) => n.removing).map((n) => [n.id, n.name])))

function NodesPage() {
  const { added, removed } = Route.useSearch()
  const { data: clusters } = useListClustersSuspense({
    query: {
      select: (res) => successData(res).items,
      refetchInterval: (query) => {
        const res = query.state.data
        return res && successData(res).items.some(busy) ? busyPoll : false
      },
    },
  })
  const [notice, setNotice] = useState(added ? `Added ${added}.` : removed ? `Removed ${removed}.` : '')
  // The notice leaves the URL once shown, so reloading the page doesn't say it again
  const navigate = Route.useNavigate()
  useEffect(() => {
    if (added || removed) void navigate({ search: {}, replace: true })
  }, [added, removed, navigate])

  // A node that was being removed has gone, or stayed because rolling it back failed
  const removing = useRef(removingNodes(clusters))
  const handlers: RemovalHandlers = {
    onRemoved: (node) => setNotice(`Removed ${node.name}.`),
    onRemoving: (node) => {
      // Followed from now, as a node with little to undo can be gone before the list sees it removing
      removing.current.set(node.id, node.name)
      setNotice(`Removing ${node.name}: Velrod rolls it back first. Its page shows how that goes.`)
    },
  }
  useEffect(() => {
    const nodes = new Map(clusters.flatMap((c) => c.nodes.map((n) => [n.id, n])))
    for (const [id, name] of removing.current) {
      const now = nodes.get(id)
      if (!now) setNotice(`Removed ${name}.`)
      else if (!now.removing) setNotice(`${name} isn't removed: rolling it back failed. Its page says why.`)
    }
    removing.current = removingNodes(clusters)
  }, [clusters])

  // Every cluster has a control plane, so no clusters means no nodes
  return (
    <div className="flex flex-col gap-4">
      <Notice message={notice} />
      {clusters.length === 0 ? <EmptyNodes /> : <NodeGroups clusters={clusters} handlers={handlers} />}
    </div>
  )
}

// A live region that appears with text already in it isn't announced reliably, so it fills in after mounting
function Notice({ message }: { message: string }) {
  const ref = useRef<HTMLParagraphElement>(null)
  useEffect(() => {
    if (ref.current) ref.current.textContent = message
  }, [message])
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
function NodeGroups({ clusters, handlers }: { clusters: Cluster[]; handlers: RemovalHandlers }) {
  return (
    <div className="flex flex-col gap-8">
      {clusters.map((cluster) => (
        <ClusterNodes key={cluster.id} cluster={cluster} handlers={handlers} />
      ))}
    </div>
  )
}

// A cluster's nodes, control planes first, under its name and what it runs
function ClusterNodes({ cluster, handlers }: { cluster: Cluster; handlers: RemovalHandlers }) {
  // A viewer has no actions, so no column for them either
  const operate = useAllowed('operate')
  return (
    <section className="flex flex-col gap-3">
      <div className="flex flex-wrap items-end gap-x-4 gap-y-2">
        <div className="flex min-w-0 flex-col gap-0.5">
          <h2 className="text-sm font-medium">
            <Link
              to="/clusters/$clusterId"
              params={{ clusterId: cluster.id }}
              className="rounded-sm underline-offset-4 outline-hidden hover:underline focus-visible:ring-3 focus-visible:ring-ring"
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
        {cluster.deleting || !operate ? null : (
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
            <TableHead scope="col">Added</TableHead>
            {operate ? (
              <TableHead scope="col" className="w-16 px-4">
                <span className="sr-only">Actions</span>
              </TableHead>
            ) : null}
          </TableRow>
        </DataTableHeader>
        <DataTableBody>
          {cluster.nodes.map((node) => (
            <DataTableRow key={node.id}>
              <DataTableRowHeader>
                <NodeLink node={node} />
              </DataTableRowHeader>
              <DataTableCell label="Role">{roleLabels[node.role]}</DataTableCell>
              <DataTableCell label="Status">
                <NodeStatusLabel status={node.status} removing={node.removing} />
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
              <DataTableCell label="Added">
                <time dateTime={node.createdAt}>{addedFormat.format(new Date(node.createdAt))}</time>
              </DataTableCell>
              {/* The control plane goes only with its cluster */}
              {operate ? (
                <DataTableCell label="Actions" className="px-4 py-1 text-end @max-xl:py-1">
                  {node.role === 'worker' && !node.removing && !cluster.deleting ? <NodeMenu node={node} {...handlers} /> : null}
                </DataTableCell>
              ) : null}
            </DataTableRow>
          ))}
        </DataTableBody>
      </DataTable>
    </section>
  )
}
