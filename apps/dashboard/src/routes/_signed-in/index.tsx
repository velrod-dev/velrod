import { Collapsible } from '@base-ui/react/collapsible'
import { useSuspenseQuery } from '@tanstack/react-query'
import { Link, createFileRoute } from '@tanstack/react-router'
import { ChevronRightIcon } from 'lucide-react'
import { useState, type ReactNode } from 'react'
import type { ClusterSummary, Overview as OverviewData } from '@/api/api.gen'
import {
  DataTable,
  DataTableBody,
  DataTableCell,
  DataTableHeader,
  DataTableRow,
  DataTableRowHeader,
} from '@/components/data-table'
import { EmptyClusters } from '@/components/empty-clusters'
import { RecentProjects } from '@/components/recent-projects'
import { LoadError } from '@/components/load-error'
import { NodeLink } from '@/components/node-links'
import { PodsCell, UsageCell } from '@/components/node-usage'
import { Trend } from '@/components/sparkline'
import { Fact } from '@/components/status'
import { StateBadge, ToneIcon } from '@/components/state-badge'
import { Button } from '@/components/ui/button'
import { TableHead, TableRow } from '@/components/ui/table'
import { plural } from '@/lib/clusters'
import { coresUnit, formatBytes, formatCores, ofTotal } from '@/lib/format'
import { nodesQuery, overviewQuery, stepValues, useLiveUpdates } from '@/lib/metrics'
import { projectsQuery } from '@/lib/projects'
import { allServicesQuery, serviceConcerns } from '@/lib/services'
import { useAllowed } from '@/hooks/use-allowed'
import { roleLabels } from '@/lib/nodes'
import { clusterViews, concerns, nodeState, worstFirst, type ClusterView, type Concern } from '@/lib/states'
import { cpuUsage, diskUsage, memoryUsage } from '@/lib/usage'
import { textLink } from '@/lib/styles'
import { cn } from '@/lib/utils'

// The home page: how everything is and what needs attention, the projects you opened lately, then every cluster at a glance,
// each opening to its nodes
export const Route = createFileRoute('/_signed-in/')({
  staticData: { title: 'Overview' },
  head: () => ({ meta: [{ title: 'Overview | Velrod' }] }),
  loader: ({ context: { queryClient } }) =>
    Promise.all([
      queryClient.query(overviewQuery()),
      queryClient.query(nodesQuery()),
      queryClient.query(projectsQuery()),
      queryClient.query(allServicesQuery()),
    ]),
  errorComponent: ({ error }) => <LoadError title="Couldn't load the overview." error={error} />,
  component: Overview,
})

function Overview() {
  const live = useLiveUpdates()
  const { data: overview } = useSuspenseQuery({ ...overviewQuery(), ...live })
  const { data: nodes } = useSuspenseQuery({ ...nodesQuery(), ...live })
  const { data: projects } = useSuspenseQuery({ ...projectsQuery(), ...live })
  const { data: services } = useSuspenseQuery({ ...allServicesQuery(), ...live })
  if (overview.clusters.length === 0) return <EmptyClusters />
  const views = clusterViews(overview.clusters, nodes)
  const list = worstFirst([...concerns(views), ...serviceConcerns(services, projects, overview.clusters)])
  return (
    <div className="flex flex-col gap-6">
      <Status views={views} concerns={list} />
      {projects.length > 0 ? <RecentProjects projects={projects} services={services} /> : <FirstProject ready={overview.clusters.some((c) => c.setUp && !c.deleting)} />}
      <Clusters overview={overview} views={views} concerns={list} />
    </div>
  )
}

// No projects yet: where to make the first, for someone who can, once a cluster is set up to run it
function FirstProject({ ready }: { ready: boolean }) {
  const deploy = useAllowed('deploy')
  if (!deploy || !ready) return null
  return (
    <p className="text-sm">
      Deploy your first app in a project of its own.{' '}
      <Link to="/projects/new" className={textLink(true)}>
        New project
      </Link>
    </p>
  )
}

// One line on how everything is, and what needs attention under it, worst first
function Status({ views, concerns }: { views: ClusterView[]; concerns: Concern[] }) {
  const nodes = views.reduce((n, v) => n + v.nodes.length, 0)
  const workloads = views.reduce((n, v) => n + (v.summary.workloads ?? 0), 0)
  const counts = `${plural(views.length, 'cluster', 'clusters')}, ${plural(nodes, 'node', 'nodes')} and ${plural(workloads, 'workload', 'workloads')}`
  const tone =
    concerns.length > 0
      ? concerns[0].state.tone
      : views.every((v) => v.state.tone === 'ok')
        ? 'ok'
        : views.some((v) => v.state.tone === 'busy')
          ? 'busy'
          : 'idle'
  const title =
    concerns.length > 0
      ? `${plural(concerns.length, 'thing needs', 'things need')} attention`
      : tone === 'ok'
        ? "Everything's ready"
        : 'Nothing needs attention'
  return (
    <section aria-labelledby="status-heading" className="flex items-start gap-2.5 rounded-lg border px-4 py-3">
      <span className="mt-0.5">
        <ToneIcon tone={tone} />
      </span>
      <div className="flex min-w-0 flex-col gap-2">
        <div className="flex flex-col gap-0.5">
          <h2 id="status-heading" className="text-[0.9375rem] font-medium">
            {title}
          </h2>
          <p className="text-sm text-muted-foreground">{counts}</p>
        </div>
        {concerns.length > 0 ? (
          <ul className="flex flex-col gap-1.5 text-sm">
            {concerns.map((c) => (
              <ConcernItem key={`${c.service?.id ?? c.node?.id ?? c.cluster.id}/${c.state.label}`} concern={c} />
            ))}
          </ul>
        ) : null}
      </div>
    </section>
  )
}

const linkClass = cn(textLink(), 'font-medium')

// A node's, cluster's or service's trouble, linking to where it's seen to: its page, or where its runs show for a run
// that failed: a node's or cluster's Operations, or a service's Releases
function ConcernItem({ concern: { state, cluster, node, service } }: { concern: Concern }) {
  const operations = state.about === 'run'
  const subject = service ? (
    <>
      <Link
        to="/projects/$projectId"
        params={{ projectId: service.projectId }}
        search={{ service: service.id, tab: operations ? 'releases' : undefined }}
        className={linkClass}
      >
        {service.name}
      </Link>{' '}
      in {service.projectName}
    </>
  ) : node ? (
    <>
      <Link to={operations ? '/nodes/$nodeId/operations' : '/nodes/$nodeId'} params={{ nodeId: node.id }} className={linkClass}>
        {node.name}
      </Link>{' '}
      in {cluster.name}
    </>
  ) : (
    <Link to={operations ? '/clusters/$clusterId/operations' : '/clusters/$clusterId'} params={{ clusterId: cluster.id }} className={linkClass}>
      {cluster.name}
    </Link>
  )
  return (
    <li className="flex items-start gap-1.5">
      <span className="mt-0.5">
        <ToneIcon tone={state.tone} />
      </span>
      <p className="min-w-0 wrap-anywhere">
        {subject}: {state.label}. {state.detail ? <span className="text-muted-foreground">{state.detail}</span> : null}
      </p>
    </li>
  )
}

// Which clusters show their nodes, as the reader left them on this browser. Until they fold one up or open it, those
// that needed attention when the page opened start open, as does a cluster alone; later updates move none.
const openKey = 'velrod:overview-open'

function storedOpen(): Record<string, boolean> {
  try {
    const value: unknown = JSON.parse(localStorage.getItem(openKey) ?? '{}')
    return typeof value === 'object' && value !== null ? (value as Record<string, boolean>) : {}
  } catch {
    return {}
  }
}

function useOpenClusters(views: ClusterView[], concerns: Concern[]) {
  const [stored, setStored] = useState(storedOpen)
  const [initial] = useState(() => new Set(views.length === 1 ? [views[0].summary.id] : concerns.map((c) => c.cluster.id)))
  const isOpen = (id: string) => stored[id] ?? initial.has(id)
  const setOpen = (ids: string[], open: boolean) => {
    // Clusters since deleted go
    const next = Object.fromEntries(Object.entries(stored).filter(([id]) => views.some((v) => v.summary.id === id)))
    for (const id of ids) next[id] = open
    setStored(next)
    try {
      localStorage.setItem(openKey, JSON.stringify(next))
    } catch {
      // Keep the choice for this visit when the browser won't store it
    }
  }
  return { isOpen, setOpen }
}

function Clusters({ overview, views, concerns }: { overview: OverviewData; views: ClusterView[]; concerns: Concern[] }) {
  const { isOpen, setOpen } = useOpenClusters(views, concerns)
  const ids = views.map((v) => v.summary.id)
  const allOpen = ids.every(isOpen)
  return (
    <section aria-labelledby="clusters-heading" className="@container flex flex-col gap-3">
      <div className="flex flex-wrap items-end justify-between gap-x-4 gap-y-2">
        <div className="flex flex-col gap-1">
          <h2 id="clusters-heading" className="text-sm font-medium">
            Clusters
          </h2>
          <p className="text-sm text-muted-foreground">
            The CPU and memory lines add up each cluster's nodes over the last hour. Open a cluster to see what each of its nodes uses now.
          </p>
        </div>
        {/* Says what it does; aria-expanded says whether every cluster is open */}
        <Button variant="outline" size="sm" aria-expanded={allOpen} onClick={() => setOpen(ids, !allOpen)}>
          {allOpen ? 'Collapse all' : 'Expand all'}
        </Button>
      </div>
      {/* One grid across the clusters, so their facts line up as columns; a stack where it's narrow */}
      <ul className="divide-y rounded-lg border @5xl:grid @5xl:grid-cols-[auto_minmax(8rem,1.3fr)_repeat(3,minmax(5.5rem,auto))_repeat(2,minmax(10.5rem,1fr))] @5xl:gap-x-6">
        {views.map((v) => (
          <ClusterCard key={v.summary.id} overview={overview} view={v} open={isOpen(v.summary.id)} onOpenChange={(open) => setOpen([v.summary.id], open)} />
        ))}
      </ul>
    </section>
  )
}

const Muted = ({ children }: { children: ReactNode }) => <span className="text-muted-foreground">{children}</span>

// A cluster's row: its state and facts, its nodes' usage together over the hour, and its nodes when it's open. The
// row's chevron button covers the row, so a click anywhere on it but its link opens it.
function ClusterCard({
  overview,
  view: { summary: c, nodes, state },
  open,
  onOpenChange,
}: {
  overview: OverviewData
  view: ClusterView
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  const last = c.points.at(-1)
  const usage = c.readAt !== undefined || c.collected
  const bounds = { ...overview, from: c.from }
  return (
    <Collapsible.Root open={open} onOpenChange={onOpenChange} render={<li />} className="@5xl:col-span-full @5xl:grid @5xl:grid-cols-subgrid">
      <div className="relative flex flex-wrap items-start gap-x-6 gap-y-3 px-4 py-3 hover:bg-muted/40 @5xl:col-span-full @5xl:grid @5xl:grid-cols-subgrid">
        <Collapsible.Trigger
          aria-label={`${c.name}'s nodes`}
          className="group -m-1 mt-0 rounded-sm p-1 text-muted-foreground outline-none focus-visible:outline-hidden after:absolute after:inset-0 hover:text-foreground focus-visible:after:ring-3 focus-visible:after:ring-ring focus-visible:after:ring-inset"
        >
          <ChevronRightIcon aria-hidden="true" className="size-4 group-data-panel-open:rotate-90 motion-safe:transition-[rotate]" />
        </Collapsible.Trigger>
        <div className="flex min-w-0 flex-col gap-0.5">
          <h3 className="text-sm font-medium wrap-anywhere">
            {/* Above the button's cover, so it stays a link */}
            <Link to="/clusters/$clusterId" params={{ clusterId: c.id }} className={`relative z-10 ${linkClass}`}>
              {c.name}
            </Link>
          </h3>
          <span className="text-sm">
            <StateBadge state={state} />
          </span>
        </div>
        {/* Its facts sit in the row's own grid, as columns shared across the clusters */}
        <dl className="contents text-sm">
          <Fact term="Nodes">{c.nodesReady !== undefined ? `${c.nodesReady} of ${c.nodes} ready` : plural(nodes.length, 'node', 'nodes')}</Fact>
          <Fact term="Workloads">{c.workloads === undefined ? <Muted>Not read</Muted> : `${c.workloadsReady} of ${c.workloads} ready`}</Fact>
          <Fact term="Warnings">{c.warnings === undefined ? <Muted>Not read</Muted> : c.warnings === 0 ? 'None' : c.warnings}</Fact>
          <Fact term="CPU">
            {usage ? (
              <Trend
                stacked
                values={stepValues(bounds, c.points, (p) => p.cpuCores)}
                max={c.cpuCapacity}
                text={ofTotal(last?.cpuCores, c.cpuCapacity, formatCores, coresUnit)}
              />
            ) : (
              <Muted>Not read</Muted>
            )}
          </Fact>
          <Fact term="Memory">
            {usage ? (
              <Trend
                stacked
                values={stepValues(bounds, c.points, (p) => p.memory)}
                max={c.memoryCapacity}
                text={ofTotal(last?.memory, c.memoryCapacity, formatBytes)}
              />
            ) : (
              <Muted>Not read</Muted>
            )}
          </Fact>
        </dl>
      </div>
      {/* Hidden until found, so the browser's find opens the cluster a node's name is in */}
      <Collapsible.Panel
        hiddenUntilFound
        className="h-(--collapsible-panel-height) overflow-hidden ease-out data-ending-style:h-0 data-starting-style:h-0 motion-safe:transition-[height] motion-safe:duration-200 motion-safe:data-ending-style:duration-150 @5xl:col-span-full [&[hidden]:not([hidden=until-found])]:hidden"
      >
        <div className="border-t bg-muted/30 px-4 py-3">
          <ClusterNodes cluster={c} nodes={nodes} />
        </div>
      </Collapsible.Panel>
    </Collapsible.Root>
  )
}

// A cluster's nodes as they are now, control planes first
function ClusterNodes({ cluster, nodes }: { cluster: ClusterSummary; nodes: ClusterView['nodes'] }) {
  return (
    <DataTable caption={`${cluster.name}'s nodes, with what each uses now`}>
      <DataTableHeader>
        <TableRow>
          <TableHead scope="col" className="px-4">
            Node
          </TableHead>
          <TableHead scope="col">Role</TableHead>
          <TableHead scope="col">Status</TableHead>
          <TableHead scope="col">CPU</TableHead>
          <TableHead scope="col">Memory</TableHead>
          <TableHead scope="col">Disk</TableHead>
          <TableHead scope="col">Pods</TableHead>
        </TableRow>
      </DataTableHeader>
      <DataTableBody>
        {nodes.map((s) => (
          <DataTableRow key={s.node.id}>
            <DataTableRowHeader>
              <NodeLink node={s.node} />
            </DataTableRowHeader>
            <DataTableCell label="Role">{roleLabels[s.node.role]}</DataTableCell>
            <DataTableCell label="Status">
              <StateBadge state={nodeState(s.node, s.health)} />
            </DataTableCell>
            <DataTableCell label="CPU">
              <UsageCell usage={cpuUsage(s)} />
            </DataTableCell>
            <DataTableCell label="Memory">
              <UsageCell usage={memoryUsage(s)} />
            </DataTableCell>
            <DataTableCell label="Disk">
              <UsageCell usage={diskUsage(s)} />
            </DataTableCell>
            <DataTableCell label="Pods">
              <PodsCell summary={s} />
            </DataTableCell>
          </DataTableRow>
        ))}
      </DataTableBody>
    </DataTable>
  )
}
