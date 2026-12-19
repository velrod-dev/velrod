import { useQuery, useSuspenseQuery } from '@tanstack/react-query'
import { createFileRoute, redirect } from '@tanstack/react-router'
import { CircleCheckIcon, CircleXIcon, LoaderCircleIcon, TriangleAlertIcon } from 'lucide-react'
import {
  getGetNodeSuspenseQueryOptions,
  type KubernetesNode,
  type MetricsRange,
  type Node,
  type NodeFilesystem,
  type NodeHealth,
  type NodeMetrics,
  type Pod,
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
import { MetricChart, type Series } from '@/components/metric-chart'
import { RangePicker } from '@/components/range-picker'
import { Trend } from '@/components/sparkline'
import { Facts, StatusLine } from '@/components/status'
import { TableHead, TableRow } from '@/components/ui/table'
import { When } from '@/components/when'
import { finishedFormat, formatBytes, formatCores, formatPerSecond, formatRate, formatShare, stepFormat } from '@/lib/format'
import {
  isMetricsRange,
  metricsRows,
  nodeHealthQuery,
  nodeMetricsQuery,
  nodePodsQuery,
  rangeWords,
  reads,
  stepValues,
  useLiveUpdates,
  usePausable,
  latestOf,
  type MetricsRow,
} from '@/lib/metrics'
import { readingStatus, type Status } from '@/lib/reading-status'
import { cn } from '@/lib/utils'

// What Velrod reads of the node every 15 seconds: its health, and its usage over a range
export const Route = createFileRoute('/_signed-in/nodes/$nodeId/')({
  staticData: { fill: true, live: true },
  validateSearch: (search: Record<string, unknown>): { range?: MetricsRange } => ({
    range: isMetricsRange(search.range) ? search.range : undefined,
  }),
  loaderDeps: ({ search }) => ({ range: search.range ?? '1h' }),
  loader: async ({ context: { queryClient }, params: { nodeId }, deps: { range } }) => {
    // Until Velrod reads the node, its checks and setup are all there is
    if (!reads(await queryClient.query(nodeHealthQuery(nodeId)))) {
      throw redirect({ to: '/nodes/$nodeId/operations', params: { nodeId }, replace: true })
    }
    // Not waited for, so a new range shows the last one's charts until its own arrive
    void queryClient.prefetchQuery(nodeMetricsQuery(nodeId, range))
  },
  component: Overview,
})

function Overview() {
  const { nodeId } = Route.useParams()
  const { data: node } = useSuspenseQuery({ ...getGetNodeSuspenseQueryOptions(nodeId), select: successData, ...usePausable() })
  const { data: health } = useSuspenseQuery({ ...nodeHealthQuery(nodeId), ...useLiveUpdates() })
  return (
    <div className="flex flex-col">
      <Health node={node} health={health} />
      {health.filesystems?.length ? <Filesystems filesystems={health.filesystems} /> : null}
      <Usage node={node} health={health} />
      <Pods node={node} />
    </div>
  )
}

const conditionTitles: Record<string, string> = {
  MemoryPressure: 'Memory pressure',
  DiskPressure: 'Disk pressure',
  PIDPressure: 'Too many processes',
  NetworkUnavailable: 'Network unavailable',
}

const warningIcon = <TriangleAlertIcon aria-hidden="true" className="size-4 text-warning" />

// How the node is: whether Velrod can read it, whether Kubernetes counts it ready, and what's wrong with it if anything
function Health({ node, health }: { node: Node; health: NodeHealth }) {
  const k = health.kubernetes
  const ready = k?.conditions.find((c) => c.type === 'Ready')
  // Conditions that only show while something's wrong, and being cordoned
  const warnings: Status[] = (k?.conditions ?? [])
    .filter((c) => c.type !== 'Ready' && c.status === 'True')
    .map((c) => ({ icon: warningIcon, title: conditionTitles[c.type] ?? c.type, text: c.message }))
  if (k?.unschedulable) warnings.push({ icon: warningIcon, title: 'Cordoned', text: 'No new Pods go to it.' })
  const lastRead = health.readAt ? <When time={health.readAt} /> : null

  let status: Status
  const reading = readingStatus(node.name, health, 'a node while its cluster is set up')
  if (reading) {
    status = reading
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
      <StatusLine status={status} />
      {warnings.length > 0 ? (
        <ul className="flex flex-col gap-2">
          {warnings.map((w) => (
            <li key={w.title}>
              <StatusLine status={w} />
            </li>
          ))}
        </ul>
      ) : null}
      {k ? <Facts facts={facts(k, health.bootedAt)} /> : null}
    </section>
  )
}

// What the node has, and what runs it
function facts(k: KubernetesNode, bootedAt?: string) {
  const rows = [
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
  if (bootedAt) {
    rows.push({ term: 'Up since', value: <time dateTime={bootedAt}>{finishedFormat.format(new Date(bootedAt))}</time> })
  }
  return rows
}

// Kubernetes starts evicting Pods when a node's filesystem has less than 10% free, by default
const nearlyFull = 0.9

// The node's local filesystems as Velrod last read them, each with how full it is
function Filesystems({ filesystems }: { filesystems: NodeFilesystem[] }) {
  return (
    <section aria-labelledby="filesystems-heading" className="flex flex-col gap-3 border-b px-4 py-3">
      <h2 id="filesystems-heading" className="text-sm font-medium">
        Filesystems
      </h2>
      <DataTable caption="Each filesystem, where it's mounted, and how full it is">
        <DataTableHeader>
          <TableRow>
            <TableHead scope="col" className="px-4">
              Mounted at
            </TableHead>
            <TableHead scope="col">Device</TableHead>
            <TableHead scope="col">Type</TableHead>
            <TableHead scope="col">Used</TableHead>
            <TableHead scope="col">Inodes used</TableHead>
          </TableRow>
        </DataTableHeader>
        <DataTableBody>
          {filesystems.map((f) => {
            const used = f.used / f.size
            const full = used >= nearlyFull
            return (
              <DataTableRow key={f.path}>
                <DataTableRowHeader className="wrap-anywhere">{f.path}</DataTableRowHeader>
                <DataTableCell label="Device" className="wrap-anywhere">
                  {f.device}
                </DataTableCell>
                <DataTableCell label="Type">{f.type}</DataTableCell>
                <DataTableCell label="Used">
                  {/* As a card, the value wraps beside its label rather than run past the edge */}
                  <span className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 @max-xl:justify-end">
                    {/* The text says the same; the bar is for scanning down the list */}
                    <span aria-hidden="true" className="h-1.5 w-16 shrink-0 overflow-hidden rounded-full bg-muted">
                      <span
                        className={cn('block h-full rounded-full', full ? 'bg-warning' : 'bg-chart-1')}
                        style={{ width: `${Math.min(used, 1) * 100}%` }}
                      />
                    </span>
                    <span className="tabular-nums">
                      {formatShare(used)}, {formatBytes(f.used)} of {formatBytes(f.size)}
                    </span>
                    {full ? (
                      <span className="flex items-center gap-1 text-warning">
                        <TriangleAlertIcon aria-hidden="true" className="size-4 shrink-0" />
                        Nearly full
                      </span>
                    ) : null}
                  </span>
                </DataTableCell>
                <DataTableCell label="Inodes used" className="tabular-nums">
                  {f.inodes ? `${formatShare((f.inodesUsed ?? 0) / f.inodes)} of ${f.inodes.toLocaleString()}` : `Not used by ${f.type}`}
                </DataTableCell>
              </DataTableRow>
            )
          })}
        </DataTableBody>
      </DataTable>
    </section>
  )
}

// The Pods on the node, as Velrod last read its cluster, once a minute, with what each used over the range the URL
// names, which the usage above it shows
function Pods({ node }: { node: Node }) {
  const { range = '1h' } = Route.useSearch()
  const { data, isPlaceholderData } = useQuery({ ...nodePodsQuery(node.id, range), ...useLiveUpdates() })
  if (!data) return null
  return (
    <section
      aria-labelledby="pods-heading"
      aria-busy={isPlaceholderData}
      className={cn('flex flex-col gap-3 border-t px-4 py-3 motion-safe:transition-opacity', isPlaceholderData && 'opacity-60')}
    >
      <div className="flex flex-col gap-1">
        <h2 id="pods-heading" className="text-sm font-medium">
          Pods
        </h2>
        {data.readAt && data.pods.length > 0 ? (
          <p className="text-sm text-muted-foreground">The CPU and memory lines cover the last {rangeWords[data.range]}, as chosen under Usage.</p>
        ) : null}
      </div>
      {!data.readAt ? (
        <p className="text-sm text-muted-foreground">Velrod reads the cluster's Pods once a minute, and they show here shortly.</p>
      ) : data.pods.length === 0 ? (
        <p className="text-sm text-muted-foreground">No Pods run on {node.name}.</p>
      ) : (
        <DataTable caption={`The Pods on ${node.name}, with what each uses now and used over the last ${rangeWords[data.range]}`}>
          <DataTableHeader>
            <TableRow>
              <TableHead scope="col" className="px-4">
                Name
              </TableHead>
              <TableHead scope="col">Namespace</TableHead>
              <TableHead scope="col">Run by</TableHead>
              <TableHead scope="col">Status</TableHead>
              <TableHead scope="col">Restarts</TableHead>
              <TableHead scope="col">CPU</TableHead>
              <TableHead scope="col">Memory</TableHead>
              <TableHead scope="col">Started</TableHead>
            </TableRow>
          </DataTableHeader>
          <DataTableBody>
            {data.pods.map((p) => (
              <DataTableRow key={`${p.namespace}/${p.name}`}>
                <DataTableRowHeader className="wrap-anywhere">{p.name}</DataTableRowHeader>
                <DataTableCell label="Namespace" className="wrap-anywhere">
                  {p.namespace}
                </DataTableCell>
                <DataTableCell label="Run by" className="wrap-anywhere">
                  {p.workloadKind ? `${p.workloadKind} ${p.workloadName}` : 'No workload'}
                </DataTableCell>
                <DataTableCell label="Status">
                  <PodStatus pod={p} />
                </DataTableCell>
                <DataTableCell label="Restarts" className="tabular-nums">
                  {p.restarts}
                </DataTableCell>
                <DataTableCell label="CPU">
                  <Trend
                    values={stepValues(data, p.points, (point) => point.cpuCores)}
                    text={p.cpuCores === undefined ? 'No reading' : `${formatCores(p.cpuCores)} cores`}
                  />
                </DataTableCell>
                <DataTableCell label="Memory">
                  <Trend values={stepValues(data, p.points, (point) => point.memory)} text={p.memory === undefined ? 'No reading' : formatBytes(p.memory)} />
                </DataTableCell>
                <DataTableCell label="Started">
                  {p.startedAt ? (
                    <When time={p.startedAt} />
                  ) : (
                    'Not yet'
                  )}
                </DataTableCell>
              </DataTableRow>
            ))}
          </DataTableBody>
        </DataTable>
      )}
    </section>
  )
}

// Running and ready, or what keeps it from being: a container's reason, such as CrashLoopBackOff, or its phase
function PodStatus({ pod }: { pod: Pod }) {
  if (pod.phase === 'Running' && pod.ready) {
    return (
      <span className="flex items-center gap-1.5 @max-xl:justify-end">
        <CircleCheckIcon aria-hidden="true" className="size-4 shrink-0 text-success" />
        Running
      </span>
    )
  }
  if (pod.phase === 'Succeeded') return <span>Completed</span>
  const why = pod.reason ?? (pod.phase === 'Running' ? `${pod.readyContainers} of ${pod.containers} containers ready` : pod.phase)
  return (
    <span className="flex items-center gap-1.5 @max-xl:justify-end">
      <TriangleAlertIcon aria-hidden="true" className="size-4 shrink-0 text-warning" />
      {why}
    </span>
  )
}

// The node's usage over the range the URL names, its charts held faded while another range loads
function Usage({ node, health }: { node: Node; health: NodeHealth }) {
  const { range = '1h' } = Route.useSearch()
  const navigate = Route.useNavigate()
  const { data, isPlaceholderData, isError } = useQuery({ ...nodeMetricsQuery(node.id, range), ...useLiveUpdates() })

  return (
    <section aria-labelledby="usage-heading" className="@container flex flex-col gap-4 px-4 py-3">
      <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2">
        <h2 id="usage-heading" className="text-sm font-medium">
          Usage
        </h2>
        <RangePicker value={range} onChange={(r) => void navigate({ search: { range: r }, replace: true })} />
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

// The node's charts, drawn before it has a reading so the page reads as charts from the start
function Charts({ node, metrics, health }: { node: Node; metrics: NodeMetrics; health: NodeHealth }) {
  const read = metrics.points.length > 0
  const kubernetes = health.kubernetes
  const rows = metricsRows(metrics)
  const workingSet = latestOf(rows, 'memoryWorkingSet')
  const available = latestOf(rows, 'memoryAvailable')
  const memoryTotal = workingSet !== undefined && available !== undefined ? workingSet + available : kubernetes?.capacity.memory
  const filesystemCapacity = latestOf(rows, 'filesystemCapacity')
  const cores = kubernetes?.capacity.cpuCores
  const common = { rows, from: Date.parse(metrics.from), to: Date.parse(metrics.to), step: metrics.step * 1000 }
  const series = (key: Series['key'], label: string, n: 1 | 2 | 3, of?: Pick<Series, 'total' | 'unit'>): Series => ({
    key,
    label,
    color: `var(--chart-${n})`,
    ...of,
  })

  return (
    <div className="flex flex-col gap-6">
      {read ? null : (
        // While Velrod can't read the node, the health above says why
        <p className="text-sm text-muted-foreground">
          {health.problem || !health.collected
            ? 'No readings in this range.'
            : `No readings yet. Velrod reads ${node.name} every 15 seconds, and the first show here shortly.`}
        </p>
      )}
      <div className="grid gap-x-8 gap-y-6 @3xl:grid-cols-2">
        <MetricChart
          {...common}
          title="CPU"
          description="I/O wait is time the CPU sat idle waiting for disks; steal is time the node's host gave other virtual machines."
          series={[series('cpuCores', 'Used', 1, { total: cores, unit: ' cores' }), series('cpuIOWait', 'I/O wait', 2), series('cpuSteal', 'Steal', 3)]}
          scale={{ max: cores, least: 1, base: 1000 }}
          format={formatCores}
        />
        <MetricChart
          {...common}
          title="Load"
          description={`How many tasks ran or waited to, over a minute.${cores ? ` Above ${formatCores(cores)}, the node's cores, some wait for one.` : ''}`}
          series={[series('load', 'Load', 1)]}
          scale={{ least: cores ?? 1, base: 1000 }}
          format={formatCores}
        />
        <MetricChart
          {...common}
          title="Memory"
          description="The memory in use that the node can't free, which Kubernetes evicts Pods by."
          series={[series('memoryWorkingSet', 'Working set', 1, { total: memoryTotal })]}
          scale={{ max: memoryTotal, base: 1024 }}
          format={formatBytes}
        />
        <MetricChart
          {...common}
          title="Disk space"
          description="The root filesystem, and the container runtime's images, which may be on it."
          series={[series('filesystemUsed', 'Root filesystem', 1, { total: filesystemCapacity }), series('imageFilesystemUsed', 'Images', 2)]}
          scale={{ max: filesystemCapacity, base: 1024 }}
          format={formatBytes}
        />
        <MetricChart
          {...common}
          title="Disk I/O"
          series={[series('diskRead', 'Read', 1), series('diskWritten', 'Written', 2)]}
          scale={{ least: 1024, base: 1024 }}
          format={formatRate}
        />
        <MetricChart
          {...common}
          title="Network"
          series={[series('networkReceive', 'Received', 1), series('networkTransmit', 'Sent', 2)]}
          scale={{ least: 1024, base: 1024 }}
          format={formatRate}
        />
        <MetricChart
          {...common}
          title="Busiest core and disk"
          description="The share of the time each was busy. One near 100% holds the node back while its averages look fine."
          series={[series('cpuBusiestCore', 'Core', 1), series('diskBusy', 'Disk', 2)]}
          scale={{ max: 1, base: 1000 }}
          format={formatShare}
        />
        <MetricChart
          {...common}
          title="Pressure"
          description="The share of the time some tasks waited for each."
          series={[series('cpuPressure', 'CPU', 1), series('memoryPressure', 'Memory', 2), series('ioPressure', 'I/O', 3)]}
          scale={{ least: 0.01, base: 1000 }}
          format={formatShare}
        />
      </div>
      {read ? <ReadingsTable metrics={metrics} rows={rows} /> : null}
    </div>
  )
}

const columns: { key: keyof Omit<MetricsRow, 't'>; label: string; format: (n: number) => string }[] = [
  { key: 'cpuCores', label: 'CPU cores', format: formatCores },
  { key: 'cpuIOWait', label: 'I/O wait cores', format: formatCores },
  { key: 'cpuSteal', label: 'Steal cores', format: formatCores },
  { key: 'cpuBusiestCore', label: 'Busiest core', format: formatShare },
  { key: 'load', label: 'Load', format: formatCores },
  { key: 'memoryWorkingSet', label: 'Memory working set', format: formatBytes },
  { key: 'filesystemUsed', label: 'Root filesystem', format: formatBytes },
  { key: 'imageFilesystemUsed', label: 'Images', format: formatBytes },
  { key: 'diskRead', label: 'Disk read', format: formatRate },
  { key: 'diskWritten', label: 'Disk written', format: formatRate },
  { key: 'diskReads', label: 'Disk reads', format: formatPerSecond },
  { key: 'diskWrites', label: 'Disk writes', format: formatPerSecond },
  { key: 'diskBusy', label: 'Busiest disk', format: formatShare },
  { key: 'networkReceive', label: 'Received', format: formatRate },
  { key: 'networkTransmit', label: 'Sent', format: formatRate },
  { key: 'networkErrors', label: 'Network errors', format: formatPerSecond },
  { key: 'networkDrops', label: 'Dropped packets', format: formatPerSecond },
  { key: 'processes', label: 'Processes', format: String },
  { key: 'cpuPressure', label: 'CPU pressure', format: formatShare },
  { key: 'memoryPressure', label: 'Memory pressure', format: formatShare },
  { key: 'ioPressure', label: 'I/O pressure', format: formatShare },
]

// Every step the charts draw, newest first, for reading exact values
function ReadingsTable({ metrics, rows }: { metrics: NodeMetrics; rows: MetricsRow[] }) {
  const read = rows.filter((r) => r.cpuCores !== undefined || r.memoryWorkingSet !== undefined).reverse()
  const time = stepFormat(metrics.step * 1000)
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
