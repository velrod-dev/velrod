import { Link, createFileRoute } from '@tanstack/react-router'
import { LoaderCircleIcon, NetworkIcon, PlugIcon, PlusIcon } from 'lucide-react'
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
import { ClusterMenu, type DeletionHandlers } from '@/components/cluster-menu'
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
import { useAllowed } from '@/hooks/use-allowed'
import { cniLabels, nodeSummary, runtimeLabels } from '@/lib/clusters'
import { cn } from '@/lib/utils'

export const Route = createFileRoute('/_signed-in/clusters/')({
  staticData: { title: 'Clusters' },
  head: () => ({ meta: [{ title: 'Clusters | Velrod' }] }),
  // Set when a cluster's page sees it deleted, to confirm it on the list
  validateSearch: (search: Record<string, unknown>): { deleted?: string } => ({
    deleted: typeof search.deleted === 'string' ? search.deleted : undefined,
  }),
  loader: ({ context }) =>
    context.queryClient.query({ ...getListClustersSuspenseQueryOptions(), staleTime: 'static' }),
  errorComponent: ({ error }) => <LoadError title="Couldn't load the clusters." error={error} />,
  component: ClustersPage,
})

const createdFormat = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' })

// How often the list asks again while a cluster is being deleted
const deletingPoll = 3000

function ClustersPage() {
  const { deleted } = Route.useSearch()
  const { data: clusters } = useListClustersSuspense({
    query: {
      select: (res) => successData(res).items,
      refetchInterval: (query) => {
        const res = query.state.data
        return res && successData(res).items.some((c) => c.deleting) ? deletingPoll : false
      },
    },
  })
  const [notice, setNotice] = useState(deleted ? `Deleted ${deleted}.` : '')
  // The notice leaves the URL once shown, so reloading the page doesn't say it again
  const navigate = Route.useNavigate()
  useEffect(() => {
    if (deleted) void navigate({ search: {}, replace: true })
  }, [deleted, navigate])

  // A cluster that was deleting has gone, or stayed because its rollback failed
  const deleting = useRef(new Map(clusters.filter((c) => c.deleting).map((c) => [c.id, c.name])))
  const handlers: DeletionHandlers = {
    onDeleted: (cluster) => setNotice(`Deleted ${cluster.name}.`),
    onDeleting: (cluster) => {
      // Followed from now, as a cluster with little to undo can be gone before the list sees it deleting
      deleting.current.set(cluster.id, cluster.name)
      setNotice(`Deleting ${cluster.name}: Velrod rolls its nodes back first. Its page shows how that goes.`)
    },
  }
  useEffect(() => {
    for (const [id, name] of deleting.current) {
      const now = clusters.find((c) => c.id === id)
      if (!now) setNotice(`Deleted ${name}.`)
      else if (!now.deleting) setNotice(`${name} isn't deleted: rolling its nodes back failed. Its page says why.`)
    }
    deleting.current = new Map(clusters.filter((c) => c.deleting).map((c) => [c.id, c.name]))
  }, [clusters])

  return (
    <div className="flex flex-col gap-4">
      <Notice message={notice} />
      {clusters.length === 0 ? <EmptyClusters /> : <ClusterList clusters={clusters} handlers={handlers} />}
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

// Secondary first, so the primary action sits at the end of the row, as in dialogs
function ClusterActions({ className }: { className?: string }) {
  return (
    <div className={cn('flex flex-wrap gap-2', className)}>
      <Link to="/clusters/connect" className={buttonVariants({ variant: 'outline' })}>
        <PlugIcon aria-hidden="true" />
        Connect existing cluster
      </Link>
      <Link to="/clusters/new" className={buttonVariants()}>
        <PlusIcon aria-hidden="true" />
        Create cluster
      </Link>
    </div>
  )
}

function EmptyClusters() {
  const operate = useAllowed('operate')
  return (
    <Empty className="border border-dashed">
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <NetworkIcon aria-hidden="true" />
        </EmptyMedia>
        <EmptyTitle>
          <h2>No clusters yet</h2>
        </EmptyTitle>
        <EmptyDescription>
          Velrod creates Kubernetes clusters with kubeadm on apt-based Linux servers it reaches over SSH.{' '}
          {operate ? 'You can also connect a cluster you already run.' : 'An operator or admin can create one, or connect one already running.'}
        </EmptyDescription>
      </EmptyHeader>
      {operate ? (
        <EmptyContent>
          <ClusterActions className="justify-center" />
        </EmptyContent>
      ) : null}
    </Empty>
  )
}

function ClusterList({ clusters, handlers }: { clusters: Cluster[]; handlers: DeletionHandlers }) {
  // A viewer has no actions, so no column for them either
  const operate = useAllowed('operate')
  return (
    <div className="flex flex-col gap-4">
      {operate ? <ClusterActions className="justify-end" /> : null}

      <DataTable caption="Clusters">
        <DataTableHeader>
          <TableRow>
            <TableHead scope="col" className="px-4">Name</TableHead>
            <TableHead scope="col">Kubernetes</TableHead>
            <TableHead scope="col">Container runtime</TableHead>
            <TableHead scope="col">CNI</TableHead>
            <TableHead scope="col">Nodes</TableHead>
            <TableHead scope="col">Created</TableHead>
            {operate ? (
              <TableHead scope="col" className="px-4">
                <span className="sr-only">Actions</span>
              </TableHead>
            ) : null}
          </TableRow>
        </DataTableHeader>
        <DataTableBody>
          {clusters.map((cluster) => (
            <DataTableRow key={cluster.id}>
              <DataTableRowHeader>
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
              </DataTableRowHeader>
              <DataTableCell label="Kubernetes" className="tabular-nums">
                {cluster.kubernetesVersion}
              </DataTableCell>
              <DataTableCell label="Container runtime">{runtimeLabels[cluster.containerRuntime]}</DataTableCell>
              <DataTableCell label="CNI">{cniLabels[cluster.cni]}</DataTableCell>
              <DataTableCell label="Nodes">{nodeSummary(cluster.nodes)}</DataTableCell>
              <DataTableCell label="Created">
                <time dateTime={cluster.createdAt}>{createdFormat.format(new Date(cluster.createdAt))}</time>
              </DataTableCell>
              {operate ? (
                <DataTableCell label="Actions" className="px-4 py-1 text-end @max-xl:py-1">
                  {cluster.deleting ? null : <ClusterMenu cluster={cluster} {...handlers} />}
                </DataTableCell>
              ) : null}
            </DataTableRow>
          ))}
        </DataTableBody>
      </DataTable>
    </div>
  )
}
