import { useSuspenseQuery } from '@tanstack/react-query'
import { Link, createFileRoute } from '@tanstack/react-router'
import { HistoryIcon, NetworkIcon, PlugIcon, PlusIcon } from 'lucide-react'
import { useEffect, useRef, useState, type ReactNode } from 'react'
import { getListClustersSuspenseQueryOptions, useListClustersSuspense, type Cluster, type ClusterActivity, type Node, type NodeSummary } from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { ClusterMenu, type DeletionHandlers } from '@/components/cluster-menu'
import { LoadError } from '@/components/load-error'
import { Notice } from '@/components/notice'
import { Operate } from '@/components/operate'
import { StateBadge, ToneIcon } from '@/components/state-badge'
import { Fact } from '@/components/status'
import { buttonVariants } from '@/components/ui/button'
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from '@/components/ui/empty'
import { When } from '@/components/when'
import { useAllowed } from '@/hooks/use-allowed'
import { activityText, cniLabels, runtimeLabels } from '@/lib/clusters'
import { coresUnit, dayFormat, formatBytes, formatCores, nameList } from '@/lib/format'
import { nodesQuery, overviewQuery, useLiveUpdates } from '@/lib/metrics'
import { clusterViews, lifecycleState, nodeState, type ClusterView, type State } from '@/lib/states'
import { cn } from '@/lib/utils'

// Every cluster: how it's built, its nodes and capacity, and what Velrod last ran on it, with what can be done to it
export const Route = createFileRoute('/_signed-in/clusters/')({
  staticData: { title: 'Clusters', live: true },
  head: () => ({ meta: [{ title: 'Clusters | Velrod' }] }),
  // Set when a cluster's page sees it deleted, to confirm it on the list
  validateSearch: (search: Record<string, unknown>): { deleted?: string } => ({
    deleted: typeof search.deleted === 'string' ? search.deleted : undefined,
  }),
  // The clusters as Velrod keeps them, with how each is and its nodes, which the Overview and Nodes pages share
  loader: ({ context: { queryClient } }) =>
    Promise.all([
      queryClient.query({ ...getListClustersSuspenseQueryOptions(), staleTime: 'static' }),
      queryClient.query(overviewQuery()),
      queryClient.query(nodesQuery()),
    ]),
  errorComponent: ({ error }) => <LoadError title="Couldn't load the clusters." error={error} />,
  component: ClustersPage,
})

// How often the list asks again while Velrod runs something on a cluster, as deleting one
const busyPoll = 3000

const running = (a?: ClusterActivity) => a?.status === 'queued' || a?.status === 'running'

function ClustersPage() {
  const { deleted } = Route.useSearch()
  const live = useLiveUpdates()
  const { data: clusters } = useListClustersSuspense({
    query: {
      select: (res) => successData(res).items,
      ...live,
      refetchInterval: (query) => {
        const res = query.state.data
        return live.refetchInterval && (res && successData(res).items.some((c) => c.deleting || running(c.activity)) ? busyPoll : live.refetchInterval)
      },
    },
  })
  const { data: overview } = useSuspenseQuery({ ...overviewQuery(), ...live })
  const { data: nodes } = useSuspenseQuery({ ...nodesQuery(), ...live })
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

  // A cluster just added may not be in the overview yet, until it asks again
  const views = new Map(clusterViews(overview.clusters, nodes).map((v) => [v.summary.id, v]))
  return (
    <div className="flex flex-col gap-4">
      <Notice message={notice} />
      {clusters.length === 0 ? (
        <EmptyClusters />
      ) : (
        <>
          <ClusterActions className="justify-end" />
          <ul className="flex flex-col gap-4">
            {clusters.map((c) => (
              <ClusterPanel key={c.id} cluster={c} view={views.get(c.id)} handlers={handlers} />
            ))}
          </ul>
        </>
      )}
    </div>
  )
}

// Secondary first, so the primary action sits at the end of the row, as in dialogs
function ClusterActions({ className }: { className?: string }) {
  return (
    <Operate>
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
    </Operate>
  )
}

// No clusters yet, with how to add one
export function EmptyClusters() {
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
      <Operate>
        <EmptyContent>
          <ClusterActions className="justify-center" />
        </EmptyContent>
      </Operate>
    </Empty>
  )
}

const linkClass = 'rounded-sm underline-offset-4 outline-none focus-visible:outline-hidden hover:underline focus-visible:ring-3 focus-visible:ring-ring'

// The releases its kubelets run, as "1.37.3", or "1.37.3 and 1.37.4" part way through an upgrade; until Velrod reads
// them, the minor version it was made or connected at
function kubernetesRelease(cluster: Cluster, nodes: NodeSummary[]) {
  const releases = [...new Set(nodes.flatMap((s) => s.health.kubernetes?.kubeletVersion.replace(/^v/, '') ?? []))]
  return releases.length > 0 ? nameList(releases.toSorted(new Intl.Collator(undefined, { numeric: true }).compare)) : cluster.kubernetesVersion
}

// The runtime and its version, as its control plane reports it, as "containerd 2.4.3"
function runtime(cluster: Cluster, nodes: NodeSummary[]) {
  const reported = nodes.find((s) => s.node.role === 'control-plane')?.health.kubernetes?.containerRuntime
  return reported ? reported.replace('://', ' ') : runtimeLabels[cluster.containerRuntime]
}

// At most this many workers show by name; past it, a link to the Nodes page says how many more there are
const maxWorkers = 10

// A cluster as it's built and kept, in one layout for all, so several clusters' facts line up to compare
function ClusterPanel({ cluster: c, view, handlers }: { cluster: Cluster; view?: ClusterView; handlers: DeletionHandlers }) {
  const nodes = view?.nodes ?? []
  const summary = view?.summary
  const capacity =
    summary?.cpuCapacity !== undefined && summary.memoryCapacity !== undefined
      ? `${formatCores(summary.cpuCapacity)}${coresUnit}, ${formatBytes(summary.memoryCapacity)}`
      : undefined
  // How each node is once Velrod reads it, and until then where its checks and setup are
  const read = new Map(nodes.map((s) => [s.node.id, s]))
  const stateOf = (n: Node) => {
    const s = read.get(n.id)
    return s ? nodeState(s.node, s.health) : lifecycleState(n)
  }
  const controlPlanes = c.nodes.filter((n) => n.role === 'control-plane')
  const workers = c.nodes.filter((n) => n.role === 'worker')
  const hidden = workers.length - maxWorkers
  return (
    <li className="@container">
      <article className="grid rounded-lg border @3xl:grid-cols-[12rem_minmax(0,1fr)]">
        <header className="flex min-w-0 flex-col gap-1 px-4 pt-4 @3xl:pb-4">
          <h2 className="text-[0.9375rem] font-medium wrap-anywhere">
            <Link to="/clusters/$clusterId" params={{ clusterId: c.id }} className={linkClass}>
              {c.name}
            </Link>
          </h2>
          {view ? (
            <p className="text-sm">
              <StateBadge state={view.state} />
            </p>
          ) : null}
          <p className="text-sm text-muted-foreground">
            {c.connected ? 'Connected' : 'Created'} <time dateTime={c.createdAt}>{dayFormat.format(new Date(c.createdAt))}</time>
          </p>
        </header>
        <dl className="grid content-start gap-x-6 gap-y-3 p-4 text-sm @xs:grid-cols-2 @3xl:ps-2 @5xl:grid-cols-4">
          <Fact term="Kubernetes">{kubernetesRelease(c, nodes)}</Fact>
          <Fact term="Container runtime">{runtime(c, nodes)}</Fact>
          <Fact term="Pod network add-on">{cniLabels[c.cni]}</Fact>
          <Fact term="Capacity">{capacity ?? <span className="text-muted-foreground">Not read</span>}</Fact>
          {/* The nodes get rows of their own, side by side once there's room */}
          <Fact term={controlPlanes.length > 1 ? 'Control planes' : 'Control plane'} className="col-span-full @3xl:col-span-1 @5xl:col-start-1">
            <NodeList nodes={controlPlanes} stateOf={stateOf} />
          </Fact>
          <Fact term="Workers" className="col-span-full @3xl:col-span-1 @5xl:col-span-3">
            {workers.length === 0 ? (
              'None'
            ) : (
              <NodeList nodes={workers.slice(0, maxWorkers)} stateOf={stateOf}>
                {hidden > 0 ? (
                  <li>
                    <Link to="/nodes" search={{ cluster: c.id }} className={chipClass}>
                      <span className={chipName}>{hidden} more</span>
                      <span className="sr-only"> of {c.name}'s workers, on the Nodes page</span>
                    </Link>
                  </li>
                ) : null}
              </NodeList>
            )}
          </Fact>
        </dl>
        <footer className="col-span-full flex flex-wrap items-center gap-x-3 gap-y-2 border-t px-4 py-2.5">
          <LatestRun cluster={c} />
          {c.deleting ? null : (
            <Operate>
              <div className="ms-auto flex items-center gap-1">
                {/* The cluster is chosen already, so the form opens on the node's own step */}
                <Link to="/nodes/new" search={{ clusterId: c.id, step: 'node' }} className={buttonVariants({ variant: 'outline', size: 'sm' })}>
                  <PlusIcon aria-hidden="true" />
                  Add node<span className="sr-only"> to {c.name}</span>
                </Link>
                <ClusterMenu cluster={c} {...handlers} />
              </div>
            </Operate>
          )}
        </footer>
      </article>
    </li>
  )
}

// Hover underlines the name, as on other links, since a darker chip takes its state text below 4.5:1
const chipClass = 'group inline-flex items-center gap-1.5 rounded-md bg-muted/50 px-2 py-0.5 outline-none focus-visible:outline-hidden focus-visible:ring-3 focus-visible:ring-ring'
const chipName = 'underline-offset-4 group-hover:underline'

// Nodes by name, each linking to its page with its state beside it, said in words unless it's Ready
function NodeList({ nodes, stateOf, children }: { nodes: Node[]; stateOf: (n: Node) => State; children?: ReactNode }) {
  return (
    <ul className="flex flex-wrap gap-1.5">
      {nodes.map((n) => {
        const state = stateOf(n)
        return (
          <li key={n.id}>
            <Link to="/nodes/$nodeId" params={{ nodeId: n.id }} className={chipClass}>
              <ToneIcon tone={state.tone} />
              <span className={chipName}>{n.name}</span>{' '}
              <span className={state.tone === 'ok' ? 'sr-only' : 'text-muted-foreground'}>{state.label}</span>
            </Link>
          </li>
        )
      })}
      {children}
    </ul>
  )
}

// Velrod's latest run on the cluster, linking to its log: the node's page for a run on it alone, else the cluster's
function LatestRun({ cluster: c }: { cluster: Cluster }) {
  const a = c.activity
  // A removed node's runs go with it, so a cluster can have run things and have none left
  if (!a) return <p className="min-w-0 flex-1 text-sm text-muted-foreground">No runs on record.</p>
  const node = a.nodeId ? c.nodes.find((n) => n.id === a.nodeId) : undefined
  const found = a.kind === 'checks' && a.status === 'done' && (node ? [node] : c.nodes).some((n) => n.status === 'checks-failed')
  const icon = running(a) ? (
    <ToneIcon tone="busy" />
  ) : a.status === 'failed' || found ? (
    <ToneIcon tone="bad" />
  ) : (
    <HistoryIcon aria-hidden="true" className="size-4 shrink-0 text-muted-foreground" />
  )
  const text = activityText(a, node?.name, found)
  return (
    <p className="flex min-w-0 flex-1 items-start gap-1.5 text-sm">
      <span className="mt-0.5">{icon}</span>
      <span className="min-w-0">
        {node ? (
          <Link to="/nodes/$nodeId/operations" params={{ nodeId: node.id }} className={linkClass}>
            {text}
          </Link>
        ) : (
          <Link to="/clusters/$clusterId/operations" params={{ clusterId: c.id }} className={linkClass}>
            {text}
          </Link>
        )}
        <span className="text-muted-foreground">
          {', '}
          <When time={a.finishedAt ?? a.createdAt} />
        </span>
      </span>
    </p>
  )
}
