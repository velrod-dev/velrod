import { Link, createFileRoute } from '@tanstack/react-router'
import { NetworkIcon, PlugIcon, PlusIcon } from 'lucide-react'
import { useEffect, useRef } from 'react'
import {
  getListClustersSuspenseQueryOptions,
  useListClustersSuspense,
  type Cluster,
  type Cni,
  type ContainerRuntime,
} from '@/api/api.gen'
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
import { cn } from '@/lib/utils'

export const Route = createFileRoute('/clusters/')({
  staticData: { title: 'Clusters' },
  head: () => ({ meta: [{ title: 'Clusters | Velrod' }] }),
  // Set after creating a cluster, to confirm it on the list
  validateSearch: (search: Record<string, unknown>): { created?: string } => ({
    created: typeof search.created === 'string' ? search.created : undefined,
  }),
  loader: ({ context }) =>
    context.queryClient.query({ ...getListClustersSuspenseQueryOptions(), staleTime: 'static' }),
  errorComponent: ({ error }) => <LoadError title="Couldn't load the clusters." error={error} />,
  component: ClustersPage,
})

const runtimeLabels: Record<ContainerRuntime, string> = { containerd: 'containerd', 'cri-o': 'CRI-O' }

const cniLabels: Record<Cni, string> = { flannel: 'Flannel', cilium: 'Cilium' }

const createdFormat = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' })

function ClustersPage() {
  const { data: clusters } = useListClustersSuspense({ query: { select: (res) => res.data.items } })
  return clusters.length === 0 ? <EmptyClusters /> : <ClusterList clusters={clusters} />
}

// A live region that appears with text already in it isn't announced reliably, so it fills in after mounting
function CreatedStatus() {
  const { created } = Route.useSearch()
  const ref = useRef<HTMLParagraphElement>(null)
  useEffect(() => {
    if (ref.current) ref.current.textContent = created ? `Created ${created}.` : ''
  }, [created])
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
          Velrod creates Kubernetes clusters with kubeadm on apt-based Linux servers it reaches over SSH. You can
          also connect a cluster you already run.
        </EmptyDescription>
      </EmptyHeader>
      <EmptyContent>
        <ClusterActions className="justify-center" />
      </EmptyContent>
    </Empty>
  )
}

function plural(count: number, one: string, many: string) {
  return `${count} ${count === 1 ? one : many}`
}

// "1 control plane, 2 workers"; a cluster without workers shows only its control planes
function nodeSummary(nodes: Cluster['nodes']) {
  const controlPlanes = nodes.filter((node) => node.role === 'control-plane').length
  const workers = nodes.length - controlPlanes
  const summary = plural(controlPlanes, 'control plane', 'control planes')
  return workers === 0 ? summary : `${summary}, ${plural(workers, 'worker', 'workers')}`
}

function ClusterList({ clusters }: { clusters: Cluster[] }) {
  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-center gap-4">
        <CreatedStatus />
        <ClusterActions className="ms-auto" />
      </div>

      <DataTable caption="Clusters">
        <DataTableHeader>
          <TableRow>
            <TableHead scope="col" className="px-4">Name</TableHead>
            <TableHead scope="col">Kubernetes</TableHead>
            <TableHead scope="col">Container runtime</TableHead>
            <TableHead scope="col">CNI</TableHead>
            <TableHead scope="col">Nodes</TableHead>
            <TableHead scope="col" className="px-4">Created</TableHead>
          </TableRow>
        </DataTableHeader>
        <DataTableBody>
          {clusters.map((cluster) => (
            <DataTableRow key={cluster.id}>
              <DataTableRowHeader>{cluster.name}</DataTableRowHeader>
              <DataTableCell label="Kubernetes" className="tabular-nums">
                {cluster.kubernetesVersion}
              </DataTableCell>
              <DataTableCell label="Container runtime">{runtimeLabels[cluster.containerRuntime]}</DataTableCell>
              <DataTableCell label="CNI">{cniLabels[cluster.cni]}</DataTableCell>
              <DataTableCell label="Nodes">{nodeSummary(cluster.nodes)}</DataTableCell>
              <DataTableCell label="Created" className="px-4">
                <time dateTime={cluster.createdAt}>{createdFormat.format(new Date(cluster.createdAt))}</time>
              </DataTableCell>
            </DataTableRow>
          ))}
        </DataTableBody>
      </DataTable>
    </div>
  )
}
