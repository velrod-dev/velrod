import { useQuery, useSuspenseQuery } from '@tanstack/react-query'
import { createFileRoute, redirect } from '@tanstack/react-router'
import { CircleCheckIcon, CircleXIcon, ClockIcon, LoaderCircleIcon, TriangleAlertIcon } from 'lucide-react'
import type { ReactNode } from 'react'
import {
  getGetNodeSuspenseQueryOptions,
  type KubernetesNode,
  type MetricsRange,
  type Node,
  type NodeHealth,
  type NodeMetrics,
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
import { Fold } from '@/components/fold'
import { finishedFormat } from '@/lib/format'
import { MetricChart, type Series } from '@/components/metric-chart'
import { TableHead, TableRow } from '@/components/ui/table'
import {
  ago,
  formatBytes,
  formatCores,
  formatRate,
  formatShare,
  isMetricsRange,
  metricsRanges,
  metricsRows,
  nodeHealthQuery,
  nodeMetricsQuery,
  readsNode,
  stepFormat,
  type MetricsRow,
} from '@/lib/metrics'
import { cn } from '@/lib/utils'

// What Velrod reads of the node every 15 seconds: its health, and its usage over a range
export const Route = createFileRoute('/_signed-in/nodes/$nodeId/')({
  staticData: { fill: true },
  validateSearch: (search: Record<string, unknown>): { range?: MetricsRange } => ({
    range: isMetricsRange(search.range) ? search.range : undefined,
  }),
  loaderDeps: ({ search }) => ({ range: search.range ?? '1h' }),
  loader: async ({ context: { queryClient }, params: { nodeId }, deps: { range } }) => {
    // Until Velrod reads the node, its checks and setup are all there is
    if (!readsNode(await queryClient.query(nodeHealthQuery(nodeId)))) {
      throw redirect({ to: '/nodes/$nodeId/operations', params: { nodeId }, replace: true })
    }
    // Not waited for, so a new range shows the last one's charts until its own arrive
    void queryClient.prefetchQuery(nodeMetricsQuery(nodeId, range))
  },
  component: Overview,
})

function Overview() {
  const { nodeId } = Route.useParams()
  const { data: node } = useSuspenseQuery({ ...getGetNodeSuspenseQueryOptions(nodeId), select: successData })
  const { data: health } = useSuspenseQuery(nodeHealthQuery(nodeId))
  return (
    <div className="flex flex-col">
      <Health node={node} health={health} />
      <Usage node={node} health={health} />
    </div>
  )
}

const conditionTitles: Record<string, string> = {
  MemoryPressure: 'Memory pressure',
  DiskPressure: 'Disk pressure',
  PIDPressure: 'Too many processes',
  NetworkUnavailable: 'Network unavailable',
}

// How the node is: whether Velrod can read it, whether Kubernetes counts it ready, and what's wrong with it if anything
function Health({ node, health }: { node: Node; health: NodeHealth }) {
  const k = health.kubernetes
  const ready = k?.conditions.find((c) => c.type === 'Ready')
  // Conditions that only show while something's wrong
  const troubles = k?.conditions.filter((c) => c.type !== 'Ready' && c.status === 'True') ?? []
  const lastRead = health.readAt ? (
    <time dateTime={health.readAt} title={finishedFormat.format(new Date(health.readAt))}>
      {ago(health.readAt)}
    </time>
  ) : null

  let status: { icon: ReactNode; title: string; text?: ReactNode }
  if (health.problem) {
    status = {
      icon: <CircleXIcon aria-hidden="true" className="size-4 text-destructive" />,
      title: `Velrod can't read ${node.name}`,
      text: (
        <>
          {health.problem} {health.problemSince ? <>It has tried since {finishedFormat.format(new Date(health.problemSince))}.</> : null}{' '}
          {lastRead ? <>Below is what it last read, {lastRead}.</> : null}
        </>
      ),
    }
  } else if (!health.collected) {
    status = {
      icon: <ClockIcon aria-hidden="true" className="size-4 text-muted-foreground" />,
      title: `Velrod isn't reading ${node.name} now`,
      text: <>It reads a node while its cluster is set up. Below is what it last read{lastRead ? <>, {lastRead}</> : null}.</>,
    }
  } else if (!k) {
    status = {
      icon: <LoaderCircleIcon aria-hidden="true" className="size-4 text-muted-foreground motion-safe:animate-spin" />,
      title: `Reading ${node.name}`,
      text: 'Velrod reads it every 15 seconds. Its first readings show here shortly.',
    }
  } else if (ready?.status === 'True') {
    status = {
      icon: <CircleCheckIcon aria-hidden="true" className="size-4 text-success" />,
      title: 'Ready',
      text: lastRead ? <>Read {lastRead}.</> : undefined,
    }
  } else {
    status = {
      icon: <CircleXIcon aria-hidden="true" className="size-4 text-destructive" />,
      title: 'Not ready',
      text: ready?.message ?? "Kubernetes doesn't count it ready, so no new Pods go to it.",
    }
  }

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
      {troubles.length > 0 || k?.unschedulable ? (
        <ul className="flex flex-col gap-2 text-sm">
          {troubles.map((c) => (
            <li key={c.type} className="flex items-start gap-1.5">
              <TriangleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-warning" />
              <div className="min-w-0">
                <p className="font-medium">{conditionTitles[c.type] ?? c.type}</p>
                {c.message ? <p className="text-muted-foreground">{c.message}</p> : null}
              </div>
            </li>
          ))}
          {k?.unschedulable ? (
            <li className="flex items-start gap-1.5">
              <TriangleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-warning" />
              <div className="min-w-0">
                <p className="font-medium">Cordoned</p>
                <p className="text-muted-foreground">No new Pods go to it.</p>
              </div>
            </li>
          ) : null}
        </ul>
      ) : null}
      {k ? <Facts k={k} /> : null}
    </section>
  )
}

// What the node has, and what runs it
function Facts({ k }: { k: KubernetesNode }) {
  const rows: { term: string; value: ReactNode }[] = [
    { term: 'CPU', value: `${formatCores(k.capacity.cpuCores)} cores, ${formatCores(k.allocatable.cpuCores)} for Pods` },
    { term: 'Memory', value: `${formatBytes(k.capacity.memory)}, ${formatBytes(k.allocatable.memory)} for Pods` },
    {
      term: 'Ephemeral storage',
      value: `${formatBytes(k.capacity.ephemeralStorage)}, ${formatBytes(k.allocatable.ephemeralStorage)} for Pods`,
    },
    { term: 'Pods', value: `Up to ${k.allocatable.pods}` },
    { term: 'Kubelet', value: k.kubeletVersion },
    // containerd://2.4.3 reads as containerd 2.4.3
    { term: 'Container runtime', value: k.containerRuntime.replace('://', ' ') },
    { term: 'Operating system', value: k.osImage },
    { term: 'Kernel', value: <span className="wrap-anywhere">{k.kernelVersion}</span> },
    { term: 'Architecture', value: k.architecture },
  ]
  return (
    <dl className="grid grid-cols-[repeat(auto-fit,minmax(11rem,1fr))] gap-x-6 gap-y-3 text-sm">
      {rows.map(({ term, value }) => (
        <div key={term} className="flex min-w-0 flex-col gap-0.5">
          <dt className="text-muted-foreground">{term}</dt>
          <dd className="tabular-nums">{value}</dd>
        </div>
      ))}
    </dl>
  )
}

// The node's usage over the range the URL names, its charts held faded while another range loads
function Usage({ node, health }: { node: Node; health: NodeHealth }) {
  const { range = '1h' } = Route.useSearch()
  const navigate = Route.useNavigate()
  const { data, isPlaceholderData, isError } = useQuery({ ...nodeMetricsQuery(node.id, range) })

  return (
    <section aria-labelledby="usage-heading" className="@container flex flex-col gap-4 px-4 py-3">
      <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2">
        <h2 id="usage-heading" className="text-sm font-medium">
          Usage
        </h2>
        <fieldset className="flex flex-wrap items-center gap-2">
          <legend className="float-start me-1 text-sm text-muted-foreground">Last</legend>
          <div className="flex flex-wrap rounded-md border p-0.5">
            {metricsRanges.map((r) => (
              <label
                key={r.value}
                className="cursor-pointer rounded-sm px-2 py-0.5 text-sm text-muted-foreground hover:text-foreground has-checked:bg-foreground has-checked:text-background has-focus-visible:ring-3 has-focus-visible:ring-ring"
              >
                <input
                  type="radio"
                  name="range"
                  value={r.value}
                  checked={range === r.value}
                  onChange={() => void navigate({ search: { range: r.value }, replace: true })}
                  className="sr-only"
                />
                {r.label}
              </label>
            ))}
          </div>
        </fieldset>
      </div>
      {data ? (
        <div aria-busy={isPlaceholderData} className={cn('motion-safe:transition-opacity', isPlaceholderData && 'opacity-60')}>
          <Charts node={node} metrics={data} health={health} />
        </div>
      ) : isError ? (
        <p className="text-sm text-muted-foreground">Velrod couldn't load the readings. It tries again in a few seconds.</p>
      ) : (
        <p className="text-sm text-muted-foreground">Loading the readings…</p>
      )}
    </section>
  )
}

// The latest reading of key in the range, from the newest step that has one
function latestOf(rows: MetricsRow[], key: keyof Omit<MetricsRow, 't'>) {
  for (let i = rows.length - 1; i >= 0; i--) {
    const v = rows[i][key]
    if (v !== undefined) return v
  }
  return undefined
}

function Charts({ node, metrics, health }: { node: Node; metrics: NodeMetrics; health: NodeHealth }) {
  if (metrics.points.length === 0) {
    // While Velrod can't read the node, the health above says why
    return (
      <p className="text-sm text-muted-foreground">
        {health.problem || !health.collected
          ? 'No readings in this range.'
          : `No readings yet. Velrod reads ${node.name} every 15 seconds, and the first show here shortly.`}
      </p>
    )
  }
  const kubernetes = health.kubernetes
  const rows = metricsRows(metrics)
  const latest = (key: keyof Omit<MetricsRow, 't'>) => latestOf(rows, key)
  const shown = (key: keyof Omit<MetricsRow, 't'>, format: (n: number) => string) => {
    const v = latest(key)
    return v === undefined ? 'No reading' : format(v)
  }
  const workingSet = latest('memoryWorkingSet')
  const available = latest('memoryAvailable')
  const memoryTotal = workingSet !== undefined && available !== undefined ? workingSet + available : kubernetes?.capacity.memory
  const filesystemCapacity = latest('filesystemCapacity')
  const common = { rows, range: metrics.range, from: Date.parse(metrics.from), to: Date.parse(metrics.to) }
  const series = (key: Series['key'], label: string, n: 1 | 2 | 3): Series => ({ key, label, color: `var(--chart-${n})` })
  const of = (value: string, total: number | undefined, format: (n: number) => string) =>
    total === undefined ? value : `${value} of ${format(total)}`

  return (
    <div className="flex flex-col gap-6">
      <div className="grid gap-x-8 gap-y-6 @3xl:grid-cols-2">
        <MetricChart
          {...common}
          title="CPU"
          series={[series('cpuCores', 'Used', 1)]}
          scale={{ max: kubernetes?.capacity.cpuCores, least: 1, base: 1000 }}
          format={formatCores}
          latest={(key) => of(shown(key, formatCores), kubernetes?.capacity.cpuCores, (n) => `${formatCores(n)} cores`)}
        />
        <MetricChart
          {...common}
          title="Memory"
          description="The memory in use that the node can't free, which Kubernetes evicts Pods by."
          series={[series('memoryWorkingSet', 'Working set', 1)]}
          scale={{ max: memoryTotal, base: 1024 }}
          format={formatBytes}
          latest={(key) => of(shown(key, formatBytes), memoryTotal, formatBytes)}
        />
        <MetricChart
          {...common}
          title="Disk"
          series={[series('filesystemUsed', 'Root filesystem', 1), series('imageFilesystemUsed', 'Images', 2)]}
          scale={{ max: filesystemCapacity, base: 1024 }}
          format={formatBytes}
          latest={(key) => (key === 'filesystemUsed' ? of(shown(key, formatBytes), filesystemCapacity, formatBytes) : shown(key, formatBytes))}
        />
        <MetricChart
          {...common}
          title="Network"
          series={[series('networkReceive', 'Received', 1), series('networkTransmit', 'Sent', 2)]}
          scale={{ least: 1024, base: 1024 }}
          format={formatRate}
          latest={(key) => shown(key, formatRate)}
        />
        <MetricChart
          {...common}
          title="Pressure"
          description="The share of the time some tasks waited for each."
          series={[series('cpuPressure', 'CPU', 1), series('memoryPressure', 'Memory', 2), series('ioPressure', 'I/O', 3)]}
          scale={{ least: 0.01, base: 1000 }}
          format={formatShare}
          latest={(key) => shown(key, formatShare)}
        />
      </div>
      <ReadingsTable metrics={metrics} rows={rows} />
    </div>
  )
}

const columns: { key: keyof Omit<MetricsRow, 't'>; label: string; format: (n: number) => string }[] = [
  { key: 'cpuCores', label: 'CPU cores', format: formatCores },
  { key: 'memoryWorkingSet', label: 'Memory working set', format: formatBytes },
  { key: 'filesystemUsed', label: 'Root filesystem', format: formatBytes },
  { key: 'imageFilesystemUsed', label: 'Images', format: formatBytes },
  { key: 'networkReceive', label: 'Received', format: formatRate },
  { key: 'networkTransmit', label: 'Sent', format: formatRate },
  { key: 'networkErrors', label: 'Network errors', format: (n) => `${formatCores(n)}/s` },
  { key: 'processes', label: 'Processes', format: String },
  { key: 'cpuPressure', label: 'CPU pressure', format: formatShare },
  { key: 'memoryPressure', label: 'Memory pressure', format: formatShare },
  { key: 'ioPressure', label: 'I/O pressure', format: formatShare },
]

// Every step the charts draw, newest first, for reading exact values
function ReadingsTable({ metrics, rows }: { metrics: NodeMetrics; rows: MetricsRow[] }) {
  const read = rows.filter((r) => r.cpuCores !== undefined || r.memoryWorkingSet !== undefined).reverse()
  const time = stepFormat(metrics.range)
  return (
    <div className="-mx-4 border-t">
      <Fold label="Readings" summary={<span className="text-muted-foreground">As a table, newest first</span>}>
        <DataTable caption="Readings">
          <DataTableHeader>
            <TableRow>
              <TableHead scope="col" className="px-4">
                Time
              </TableHead>
              {columns.map((c) => (
                <TableHead key={c.key} scope="col">
                  {c.label}
                </TableHead>
              ))}
            </TableRow>
          </DataTableHeader>
          <DataTableBody>
            {read.map((r) => (
              <DataTableRow key={r.t}>
                <DataTableRowHeader>
                  <time dateTime={new Date(r.t).toISOString()}>{time(r.t)}</time>
                </DataTableRowHeader>
                {columns.map((c) => {
                  const v = r[c.key]
                  return (
                    <DataTableCell key={c.key} label={c.label} className="tabular-nums">
                      {v === undefined ? '' : c.format(v)}
                    </DataTableCell>
                  )
                })}
              </DataTableRow>
            ))}
          </DataTableBody>
        </DataTable>
      </Fold>
    </div>
  )
}
