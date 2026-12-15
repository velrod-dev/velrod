import { useQuery, useSuspenseQuery } from '@tanstack/react-query'
import { Link, createFileRoute, redirect } from '@tanstack/react-router'
import { CircleCheckIcon, CircleXIcon, ClockIcon, LoaderCircleIcon, TriangleAlertIcon } from 'lucide-react'
import type { ReactNode } from 'react'
import {
  getGetClusterSuspenseQueryOptions,
  type Cluster,
  type ClusterMetrics,
  type ClusterState,
  type MetricsRange,
  type UsagePoint,
  type Workload,
  type WorkloadMetrics,
} from '@/api/api.gen'
import { successData } from '@/api/fetch'
import {
  DataTable,
  DataTableBody,
  DataTableCell,
  DataTableHeader,
  DataTableRow,
  DataTableRowHeader,
} from '@/components/data-table'
import { RangePicker } from '@/components/range-picker'
import { Trend } from '@/components/sparkline'
import { TableHead, TableRow } from '@/components/ui/table'
import { finishedFormat, nameList } from '@/lib/format'
import {
  ago,
  clusterMetricsQuery,
  clusterStateQuery,
  formatBytes,
  formatCores,
  isMetricsRange,
  rangeWords,
  readsCluster,
  stepValues,
  workloadMetricsQuery,
} from '@/lib/metrics'
import { cn } from '@/lib/utils'

// What Velrod reads of the cluster: once a minute its control plane, workloads and warnings, and every 15 seconds
// each node's usage, over a range
export const Route = createFileRoute('/_signed-in/clusters/$clusterId/')({
  staticData: { fill: true },
  validateSearch: (search: Record<string, unknown>): { range?: MetricsRange } => ({
    range: isMetricsRange(search.range) ? search.range : undefined,
  }),
  loaderDeps: ({ search }) => ({ range: search.range ?? '1h' }),
  loader: async ({ context: { queryClient }, params: { clusterId }, deps: { range } }) => {
    // Until Velrod reads the cluster, its checks and setup are all there is
    if (!readsCluster(await queryClient.query(clusterStateQuery(clusterId)))) {
      throw redirect({ to: '/clusters/$clusterId/operations', params: { clusterId }, replace: true })
    }
    // Not waited for, so a new range shows the last one's lines until its own arrive
    void queryClient.prefetchQuery(clusterMetricsQuery(clusterId, range))
    void queryClient.prefetchQuery(workloadMetricsQuery(clusterId, range))
  },
  component: Overview,
})

function Overview() {
  const { clusterId } = Route.useParams()
  const { data: cluster } = useSuspenseQuery({ ...getGetClusterSuspenseQueryOptions(clusterId), select: successData })
  const { data: state } = useSuspenseQuery(clusterStateQuery(clusterId))
  return (
    <div className="flex flex-col">
      <Health cluster={cluster} state={state} />
      <Usage cluster={cluster} state={state} />
      {state.events ? <Warnings events={state.events} /> : null}
    </div>
  )
}

const componentTitles: Record<string, string> = {
  etcd: 'etcd',
  'kube-apiserver': 'API server',
  'kube-controller-manager': 'controller manager',
  'kube-scheduler': 'scheduler',
}

// How the cluster is: whether Velrod can read it, and whether its control plane and nodes are ready
function Health({ cluster, state }: { cluster: Cluster; state: ClusterState }) {
  const lastRead = state.readAt ? (
    <time dateTime={state.readAt} title={finishedFormat.format(new Date(state.readAt))}>
      {ago(state.readAt)}
    </time>
  ) : null
  const cp = state.controlPlane
  const notReady = (state.nodes ?? 0) - (state.nodesReady ?? 0)
  const down = cp?.components.filter((c) => !c.ready) ?? []

  let status: { icon: ReactNode; title: string; text?: ReactNode }
  if (state.problem) {
    status = {
      icon: <CircleXIcon aria-hidden="true" className="size-4 text-destructive" />,
      title: `Velrod can't read ${cluster.name}`,
      text: (
        <>
          {state.problem} {state.problemSince ? <>It has tried since {finishedFormat.format(new Date(state.problemSince))}.</> : null}{' '}
          {lastRead ? <>Below is what it last read, {lastRead}.</> : null}
        </>
      ),
    }
  } else if (!state.collected) {
    status = {
      icon: <ClockIcon aria-hidden="true" className="size-4 text-muted-foreground" />,
      title: `Velrod isn't reading ${cluster.name} now`,
      text: <>It reads a cluster while it's set up. Below is what it last read{lastRead ? <>, {lastRead}</> : null}.</>,
    }
  } else if (!cp) {
    status = {
      icon: <LoaderCircleIcon aria-hidden="true" className="size-4 text-muted-foreground motion-safe:animate-spin" />,
      title: `Reading ${cluster.name}`,
      text: 'Velrod reads it once a minute. What it finds shows here shortly.',
    }
  } else if (!cp.ready) {
    status = {
      icon: <CircleXIcon aria-hidden="true" className="size-4 text-destructive" />,
      title: 'Control plane not ready',
      text:
        cp.failedChecks.length > 0
          ? `The API server says these of its checks failed: ${nameList(cp.failedChecks)}.`
          : "The API server says it isn't ready.",
    }
  } else if (notReady > 0) {
    status = {
      icon: <TriangleAlertIcon aria-hidden="true" className="size-4 text-warning" />,
      title: notReady === 1 ? `1 of ${state.nodes} nodes isn't ready` : `${notReady} of ${state.nodes} nodes aren't ready`,
      text: lastRead ? <>Read {lastRead}.</> : undefined,
    }
  } else {
    status = {
      icon: <CircleCheckIcon aria-hidden="true" className="size-4 text-success" />,
      title: 'Ready',
      text: lastRead ? <>Its control plane and every node are ready. Read {lastRead}.</> : undefined,
    }
  }

  const workloads = state.workloads ?? []
  const readyWorkloads = workloads.filter((w) => w.ready >= w.desired).length
  return (
    <section aria-labelledby="health-heading" className="flex flex-col gap-3 border-b px-4 py-3">
      <h2 id="health-heading" className="sr-only">
        Health
      </h2>
      <div className="flex items-start gap-1.5 text-sm">
        <span className="mt-0.5 shrink-0">{status.icon}</span>
        <div className="min-w-0">
          <p className="font-medium">{status.title}</p>
          {status.text ? <p className="text-muted-foreground">{status.text}</p> : null}
        </div>
      </div>
      {cp ? (
        <dl className="grid grid-cols-[repeat(auto-fit,minmax(11rem,1fr))] gap-x-6 gap-y-3 text-sm">
          <Fact term="Nodes">
            {state.nodesReady} of {state.nodes} ready
          </Fact>
          <Fact term="Control plane">
            {down.length > 0
              ? `${nameList(down.map((c) => `${componentTitles[c.name] ?? c.name} on ${c.node}`))} not ready`
              : cp.components.length > 0
                ? `All ${cp.components.length} components ready`
                : 'Ready'}
          </Fact>
          <Fact term="Workloads">
            {workloads.length === 0 ? 'None' : `${readyWorkloads} of ${workloads.length} ready`}
          </Fact>
          <Fact term="Warnings">{state.events?.length ? `${state.events.length} in the last hour` : 'None in the last hour'}</Fact>
        </dl>
      ) : null}
    </section>
  )
}

function Fact({ term, children }: { term: string; children: ReactNode }) {
  return (
    <div className="flex min-w-0 flex-col gap-0.5">
      <dt className="text-muted-foreground">{term}</dt>
      <dd className="tabular-nums">{children}</dd>
    </div>
  )
}

// What the nodes and workloads used over the range the URL names, each as a small line beside where it ends, held
// faded while another range loads
function Usage({ cluster, state }: { cluster: Cluster; state: ClusterState }) {
  const { range = '1h' } = Route.useSearch()
  const navigate = Route.useNavigate()
  const nodes = useQuery(clusterMetricsQuery(cluster.id, range))
  const workloads = useQuery(workloadMetricsQuery(cluster.id, range))
  const loading = nodes.isPlaceholderData || workloads.isPlaceholderData
  return (
    <section aria-labelledby="usage-heading" className="flex flex-col gap-3 border-b px-4 py-3">
      <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2">
        <h2 id="usage-heading" className="text-sm font-medium">
          Usage
        </h2>
        <RangePicker value={range} onChange={(r) => void navigate({ search: { range: r }, replace: true })} />
      </div>
      {nodes.data ? (
        <div aria-busy={loading} className={cn('flex flex-col gap-3 motion-safe:transition-opacity', loading && 'opacity-60')}>
          <h3 className="text-sm font-medium">Nodes</h3>
          <NodesTable cluster={cluster} metrics={nodes.data} />
          {state.workloads ? (
            <>
              <h3 className="pt-2 text-sm font-medium">Workloads</h3>
              <WorkloadsTable workloads={state.workloads} metrics={workloads.data} range={range} />
            </>
          ) : null}
        </div>
      ) : nodes.isError ? (
        <p className="text-sm text-muted-foreground">Velrod couldn't load the readings. It tries again in a few seconds.</p>
      ) : (
        <p className="text-sm text-muted-foreground">Loading the readings…</p>
      )}
    </section>
  )
}

// A reading of a total, as "0.08 of 2 cores", or the reading alone when the total isn't known
function ofTotal(value: number | undefined, total: number | undefined, format: (n: number) => string, unit = '') {
  if (value === undefined) return 'No reading'
  return total === undefined ? `${format(value)}${unit}` : `${format(value)} of ${format(total)}${unit}`
}

function NodesTable({ cluster, metrics }: { cluster: Cluster; metrics: ClusterMetrics }) {
  const byId = new Map(metrics.nodes.map((n) => [n.nodeId, n]))
  return (
    <DataTable caption={`Each node's CPU and memory over the last ${rangeWords[metrics.range]}`}>
      <DataTableHeader>
        <TableRow>
          <TableHead scope="col" className="px-4">
            Node
          </TableHead>
          <TableHead scope="col">Status</TableHead>
          <TableHead scope="col">CPU</TableHead>
          <TableHead scope="col">Memory</TableHead>
        </TableRow>
      </DataTableHeader>
      <DataTableBody>
        {cluster.nodes.map((node) => {
          const m = byId.get(node.id)
          const points = m?.points ?? []
          const last = points.at(-1)
          const memoryTotal =
            m?.memoryCapacity ??
            (last?.memoryWorkingSet !== undefined && last.memoryAvailable !== undefined ? last.memoryWorkingSet + last.memoryAvailable : undefined)
          return (
            <DataTableRow key={node.id}>
              <DataTableRowHeader>
                <Link to="/nodes/$nodeId" params={{ nodeId: node.id }} className="underline-offset-4 hover:underline">
                  {node.name}
                </Link>
              </DataTableRowHeader>
              <DataTableCell label="Status">
                <NodeStatus problem={m?.problem} ready={m?.ready} />
              </DataTableCell>
              <DataTableCell label="CPU">
                <Trend
                  values={stepValues(metrics, points, (p) => p.cpuCores)}
                  max={m?.cpuCapacity}
                  text={ofTotal(last?.cpuCores, m?.cpuCapacity, formatCores, ' cores')}
                />
              </DataTableCell>
              <DataTableCell label="Memory">
                <Trend
                  values={stepValues(metrics, points, (p) => p.memoryWorkingSet)}
                  max={memoryTotal}
                  text={ofTotal(last?.memoryWorkingSet, memoryTotal, formatBytes)}
                />
              </DataTableCell>
            </DataTableRow>
          )
        })}
      </DataTableBody>
    </DataTable>
  )
}

function NodeStatus({ problem, ready }: { problem?: string; ready?: boolean }) {
  if (problem) {
    return (
      <span className="flex items-center gap-1.5">
        <CircleXIcon aria-hidden="true" className="size-4 shrink-0 text-destructive" />
        Can't read it
      </span>
    )
  }
  if (ready === undefined) return <span className="text-muted-foreground">Not read yet</span>
  return ready ? (
    <span className="flex items-center gap-1.5">
      <CircleCheckIcon aria-hidden="true" className="size-4 shrink-0 text-success" />
      Ready
    </span>
  ) : (
    <span className="flex items-center gap-1.5">
      <CircleXIcon aria-hidden="true" className="size-4 shrink-0 text-destructive" />
      Not ready
    </span>
  )
}

// The cluster's Deployments, StatefulSets and DaemonSets: what their Pods use now, and used together over the range
function WorkloadsTable({ workloads, metrics, range }: { workloads: Workload[]; metrics?: WorkloadMetrics; range: MetricsRange }) {
  if (workloads.length === 0) {
    return <p className="text-sm text-muted-foreground">The cluster has no Deployments, StatefulSets or DaemonSets.</p>
  }
  const history = new Map(metrics?.workloads.map((w) => [`${w.kind}/${w.namespace}/${w.name}`, w.points]))
  const trend = (w: Workload, value: (p: UsagePoint) => number | undefined) =>
    metrics ? stepValues(metrics, history.get(`${w.kind}/${w.namespace}/${w.name}`) ?? [], value) : []
  return (
    <DataTable caption={`Each Deployment, StatefulSet and DaemonSet, with what its Pods use now and used over the last ${rangeWords[range]}`}>
      <DataTableHeader>
        <TableRow>
          <TableHead scope="col" className="px-4">
            Name
          </TableHead>
          <TableHead scope="col">Namespace</TableHead>
          <TableHead scope="col">Kind</TableHead>
          <TableHead scope="col">Ready</TableHead>
          <TableHead scope="col">Restarts</TableHead>
          <TableHead scope="col">CPU</TableHead>
          <TableHead scope="col">Memory</TableHead>
        </TableRow>
      </DataTableHeader>
      <DataTableBody>
        {workloads.map((w) => (
          <DataTableRow key={`${w.kind}/${w.namespace}/${w.name}`}>
            <DataTableRowHeader>{w.name}</DataTableRowHeader>
            <DataTableCell label="Namespace">{w.namespace}</DataTableCell>
            <DataTableCell label="Kind">{w.kind}</DataTableCell>
            <DataTableCell label="Ready" className="tabular-nums">
              {w.ready >= w.desired ? (
                `${w.ready} of ${w.desired}`
              ) : (
                <span className="flex items-center gap-1.5 @max-xl:justify-end">
                  <TriangleAlertIcon aria-hidden="true" className="size-4 shrink-0 text-warning" />
                  {w.ready} of {w.desired}, not all ready
                </span>
              )}
            </DataTableCell>
            <DataTableCell label="Restarts" className="tabular-nums">
              {w.restarts}
            </DataTableCell>
            <DataTableCell label="CPU">
              <Trend values={trend(w, (p) => p.cpuCores)} text={w.cpuCores === undefined ? 'No reading' : `${formatCores(w.cpuCores)} cores`} />
            </DataTableCell>
            <DataTableCell label="Memory">
              <Trend values={trend(w, (p) => p.memory)} text={w.memory === undefined ? 'No reading' : formatBytes(w.memory)} />
            </DataTableCell>
          </DataTableRow>
        ))}
      </DataTableBody>
    </DataTable>
  )
}

// What Kubernetes warned of in the last hour, newest first
function Warnings({ events }: { events: NonNullable<ClusterState['events']> }) {
  return (
    <section aria-labelledby="warnings-heading" className="flex flex-col gap-3 px-4 py-3">
      <h2 id="warnings-heading" className="text-sm font-medium">
        Warnings in the last hour
      </h2>
      {events.length === 0 ? (
        <p className="text-sm text-muted-foreground">Kubernetes warned of nothing in the last hour.</p>
      ) : (
        <DataTable caption="Kubernetes's warnings of the last hour, newest first">
          <DataTableHeader>
            <TableRow>
              <TableHead scope="col" className="px-4">
                Last seen
              </TableHead>
              <TableHead scope="col">About</TableHead>
              <TableHead scope="col">Reason</TableHead>
              <TableHead scope="col">Message</TableHead>
              <TableHead scope="col">Times</TableHead>
            </TableRow>
          </DataTableHeader>
          <DataTableBody>
            {events.map((e, i) => (
              <DataTableRow key={`${e.at}/${e.kind}/${e.name}/${e.reason}/${i}`}>
                <DataTableRowHeader>
                  <time dateTime={e.at} title={finishedFormat.format(new Date(e.at))}>
                    {ago(e.at)}
                  </time>
                </DataTableRowHeader>
                <DataTableCell label="About" className="wrap-anywhere">
                  {e.kind} {e.namespace ? `${e.namespace}/${e.name}` : e.name}
                </DataTableCell>
                <DataTableCell label="Reason">{e.reason}</DataTableCell>
                <DataTableCell label="Message" className="whitespace-normal wrap-anywhere @xl:min-w-64">
                  {e.message}
                </DataTableCell>
                <DataTableCell label="Times" className="tabular-nums">
                  {e.count}
                </DataTableCell>
              </DataTableRow>
            ))}
          </DataTableBody>
        </DataTable>
      )}
    </section>
  )
}
