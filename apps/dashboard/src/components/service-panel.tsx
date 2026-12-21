import { useQuery, useSuspenseQuery } from '@tanstack/react-query'
import { Link, useNavigate } from '@tanstack/react-router'
import {
  BanIcon,
  CirclePlayIcon,
  CircleStopIcon,
  CircleXIcon,
  RefreshCwIcon,
  RocketIcon,
  TriangleAlertIcon,
  XIcon,
  type LucideIcon,
} from 'lucide-react'
import { useEffect, useRef, useState, type KeyboardEvent, type ReactNode } from 'react'
import type { MetricsRange, NodeSummary, Project, ReplicaStop, Service, ServiceEventKind } from '@/api/api.gen'
import { AppLogs } from '@/components/app-logs'
import { RangePicker } from '@/components/range-picker'
import { ServiceUsage } from '@/components/service-usage'
import { useLiveUpdates, workloadMetricsQuery } from '@/lib/metrics'
import { CopyButton } from '@/components/copy-button'
import {
  DataTable,
  DataTableBody,
  DataTableCell,
  DataTableHeader,
  DataTableRow,
  DataTableRowHeader,
} from '@/components/data-table'
import { Notice } from '@/components/notice'
import { Deploy } from '@/components/operate'
import { useServiceActions } from '@/components/service-actions'
import { ServiceIcon } from '@/components/service-icon'
import { ServiceReleases } from '@/components/service-releases'
import { ServiceSettingsForm } from '@/components/service-settings'
import { ServiceVariables } from '@/components/service-variables'
import { StateBadge } from '@/components/state-badge'
import { Facts } from '@/components/status'
import { Button } from '@/components/ui/button'
import { TableHead, TableRow } from '@/components/ui/table'
import { useAllowed } from '@/hooks/use-allowed'
import { ago, dayFormat, finishedFormat } from '@/lib/format'
import {
  privateAddress,
  serviceEventsQuery,
  serviceState,
  serviceTabs,
  servicesQuery,
  shortImage,
  stopped,
  type ProjectSearch,
  type ServiceTab,
} from '@/lib/services'
import { cn } from '@/lib/utils'
import { tabClass, textLink } from '@/lib/styles'

const tabLabels: Record<ServiceTab, string> = {
  overview: 'Overview',
  releases: 'Releases',
  metrics: 'Metrics',
  logs: 'Logs',
  variables: 'Variables',
  settings: 'Settings',
}

// What closing the panel drops from the URL: everything about the service it showed
const closed = (prev: ProjectSearch): ProjectSearch => ({ ...prev, service: undefined, tab: undefined, release: undefined, filter: undefined, wrap: undefined })

/**
 * One service, docked beside the project's list of them rather than over it, so the list stays in reach. Its tabs are
 * links, so each is a URL to share. Close, or Esc outside a field, closes it and returns focus to the service's row.
 */
export function ServicePanel({
  project,
  service,
  serviceId,
  tab,
  search,
  nodes,
}: {
  project: Project
  // Missing when the URL names a service the project doesn't have, as one deleted since
  service?: Service
  serviceId: string
  tab: ServiceTab
  search: ProjectSearch
  nodes: NodeSummary[]
}) {
  const navigate = useNavigate()
  const headingRef = useRef<HTMLHeadingElement>(null)

  // Opening another service moves focus to its name, as a page would; the list may be hidden beside it on a phone
  useEffect(() => {
    headingRef.current?.focus()
  }, [serviceId])

  const close = () => {
    void navigate({ to: '/projects/$projectId', params: { projectId: project.id }, search: closed, replace: false }).then(() =>
      document.querySelector<HTMLElement>(`[data-service-link="${CSS.escape(serviceId)}"]`)?.focus(),
    )
  }
  const onKeyDown = (e: KeyboardEvent) => {
    const target = e.target as Element
    // Esc in a field undoes what's typed, and in a dialog closes it, so neither closes the panel
    if (e.key !== 'Escape' || e.defaultPrevented || target.closest('dialog, input, textarea, select')) return
    close()
  }

  return (
    <aside
      aria-labelledby="service-heading"
      onKeyDown={onKeyDown}
      className="flex min-h-0 w-full flex-col overflow-y-auto overscroll-contain border-s lg:w-[min(40rem,55%)] lg:shrink-0"
    >
      <div className="sticky top-0 z-20 shrink-0 bg-background">
        <div className="flex items-start gap-2 px-4 pt-3 pb-2">
          {service ? <ServiceIcon service={service} className="mt-0.5 size-5 shrink-0 text-muted-foreground" /> : null}
          <div className="flex min-w-0 flex-1 flex-col gap-1">
            <h2
              id="service-heading"
              ref={headingRef}
              tabIndex={-1}
              className="text-[0.9375rem] font-medium wrap-anywhere outline-none"
            >
              {service?.name ?? 'Service not found'}
            </h2>
            {service ? (
              <span className="text-sm">
                <StateBadge state={serviceState(service)} />
              </span>
            ) : null}
          </div>
          <Button type="button" variant="ghost" size="icon-sm" onClick={close} className="-me-1.5 pointer-coarse:size-10">
            <XIcon aria-hidden="true" />
            <span className="sr-only">Close {service?.name ?? 'the service'}</span>
          </Button>
        </div>
        {service ? (
          <nav aria-label={`${service.name}'s sections`} className="border-b px-1">
            {/* Wider than a phone, so it scrolls, fading at each edge with more beyond, as the guide's tabs do */}
            <ul className="scroll-fade-x flex overflow-x-auto [scrollbar-width:none]">
              {serviceTabs.map((t) => {
                const link = (
                  <li key={t} className="shrink-0">
                    <Link
                      to="/projects/$projectId"
                      params={{ projectId: project.id }}
                      search={(prev) => ({ ...prev, tab: t === 'overview' ? undefined : t, release: undefined })}
                      aria-current={t === tab ? 'page' : undefined}
                      className={tabClass}
                    >
                      {tabLabels[t]}
                    </Link>
                  </li>
                )
                return t === 'settings' ? <Deploy key={t}>{link}</Deploy> : link
              })}
            </ul>
          </nav>
        ) : null}
      </div>
      <div className="flex flex-1 flex-col">
        {!service ? (
          <p className="px-4 py-3 text-sm">The project has no such service. It may have been deleted.</p>
        ) : tab === 'releases' ? (
          <ServiceReleases service={service} search={search} />
        ) : tab === 'metrics' ? (
          <ServiceMetrics project={project} service={service} />
        ) : tab === 'logs' ? (
          <ServiceLogs project={project} service={service} />
        ) : tab === 'variables' ? (
          <ServiceVariables service={service} />
        ) : tab === 'settings' ? (
          <ServiceSettingsForm project={project} service={service} />
        ) : (
          <ServiceOverview project={project} service={service} nodes={nodes} />
        )}
      </div>
    </aside>
  )
}

// How the service is: its state with why, what it can do, where it's reached, what runs, each replica, and what happened
function ServiceOverview({ project, service: s, nodes }: { project: Project; service: Service; nodes: NodeSummary[] }) {
  const state = serviceState(s)
  const address = privateAddress(s)
  const live = s.live
  const facts: { term: string; value: ReactNode }[] = [
    {
      term: 'Address in the project',
      value: address ? (
        <span className="flex min-w-0 items-center gap-1">
          <span className="min-w-0 font-mono text-xs wrap-anywhere">{address}</span>
          <CopyButton text={address} label={`Copy ${address}`} className="size-7" />
        </span>
      ) : (
        <span className="text-muted-foreground">None: it listens on no port</span>
      ),
    },
    {
      term: 'Image',
      value: live?.image ? (
        <span className="font-mono text-xs wrap-anywhere" title={live.image}>
          {shortImage(live.image)}
          <span className="text-muted-foreground"> at {live.image.split('@')[1]?.slice(0, 19)}</span>
        </span>
      ) : (
        <span className="font-mono text-xs wrap-anywhere">{shortImage(s.settings.image)}</span>
      ),
    },
    {
      term: 'Size',
      value: `${(live ?? s).settings.cpu} millicores, ${(live ?? s).settings.memory} MiB`,
    },
    ...((live ?? s).settings.preDeploy
      ? [
          {
            term: 'Before each deploy',
            value: <span className="font-mono text-xs wrap-anywhere">{(live ?? s).settings.preDeploy}</span>,
          },
        ]
      : []),
    {
      term: 'Created',
      value: (
        <>
          <time dateTime={s.createdAt}>{dayFormat.format(new Date(s.createdAt))}</time>
          {s.createdBy ? ` by ${s.createdBy}` : null}
        </>
      ),
    },
  ]
  return (
    <div className="flex flex-col gap-6 px-4 py-4">
      <Operations project={project} service={s} />
      {state.detail ? <p className="text-sm text-pretty">{state.detail}</p> : null}
      {s.staged && s.live ? (
        <p className="text-sm text-pretty text-muted-foreground">
          Its settings have changes that aren't deployed, so what runs is v{s.live.number}'s.
        </p>
      ) : null}
      <Facts facts={facts} />
      <NodePorts service={s} nodes={nodes} />
      <section aria-labelledby="replicas-heading" className="flex flex-col gap-3">
        <h3 id="replicas-heading" className="text-sm font-medium">
          Replicas
        </h3>
        {s.status && s.status.replicas.length > 0 ? (
          <DataTable caption={`${s.name}'s replicas`}>
            <DataTableHeader>
              <TableRow>
                <TableHead scope="col" className="px-4">
                  Replica
                </TableHead>
                <TableHead scope="col">Node</TableHead>
                <TableHead scope="col">Ready</TableHead>
                <TableHead scope="col">Restarts</TableHead>
                <TableHead scope="col">Release</TableHead>
              </TableRow>
            </DataTableHeader>
            <DataTableBody>
              {s.status.replicas.map((r) => (
                <DataTableRow key={r.name}>
                  <DataTableRowHeader className="font-mono text-xs font-normal">{r.name}</DataTableRowHeader>
                  <DataTableCell label="Node">{r.node ?? <span className="text-muted-foreground">Not placed yet</span>}</DataTableCell>
                  <DataTableCell label="Ready">
                    {/* One piece, so a stacked row keeps it together beside its label */}
                    <span>
                      {r.ready ? 'Yes' : r.reason ? `No, ${r.reason}` : 'No'}
                      {r.ready && r.startedAt ? (
                        <span className="text-muted-foreground">, started {ago(r.startedAt)}</span>
                      ) : null}
                    </span>
                  </DataTableCell>
                  <DataTableCell label="Restarts">
                    {/* How it last stopped wraps below the count, so the column stays narrow */}
                    <span className="flex flex-col">
                      <span className="tabular-nums">{r.restarts}</span>
                      {r.lastStop ? (
                        <span className="max-w-48 text-xs whitespace-normal text-muted-foreground">{lastStopText(r.lastStop)}</span>
                      ) : null}
                    </span>
                  </DataTableCell>
                  <DataTableCell label="Release">v{r.release}</DataTableCell>
                </DataTableRow>
              ))}
            </DataTableBody>
          </DataTable>
        ) : (
          <p className="text-sm text-muted-foreground">
            {stopped(s) ? 'None: it runs none while stopped.' : 'None running yet.'}
          </p>
        )}
      </section>
      <Activity service={s} />
    </div>
  )
}

// What runs of the service: restarting, stopping or starting it, or cancelling its deploy, for those who may deploy
function Operations({ project, service }: { project: Project; service: Service }) {
  const [notice, setNotice] = useState('')
  const actions = useServiceActions(project, useAllowed('deploy'), setNotice)
  const operations = actions.operations(service)
  return (
    <>
      <Notice message={notice} />
      {operations.length > 0 ? (
        <div className="flex flex-wrap gap-2">
          {operations.map(({ label, icon: Icon, run }) => (
            <Button key={label} size="sm" variant="outline" onClick={run}>
              <Icon aria-hidden="true" />
              {label}
            </Button>
          ))}
        </div>
      ) : null}
      {actions.dialogs}
    </>
  )
}

// How a replica's container last stopped, as "Last stopped with exit code 1, 2 minutes ago"
function lastStopText(stop: ReplicaStop) {
  const how =
    stop.reason === 'OOMKilled'
      ? 'out of memory'
      : stop.exitCode === 0
        ? 'on its own, with exit code 0'
        : `with exit code ${stop.exitCode}`
  return `Last stopped ${how}, ${ago(stop.at)}`
}

const eventIcons: Record<ServiceEventKind, LucideIcon> = {
  deployed: RocketIcon,
  deploy_failed: CircleXIcon,
  deploy_cancelled: BanIcon,
  restarted: RefreshCwIcon,
  stopped: CircleStopIcon,
  started: CirclePlayIcon,
  replica_crashed: TriangleAlertIcon,
  replica_out_of_memory: TriangleAlertIcon,
}

// What went wrong, whose icon takes the danger color beside words that say so
const troubles = new Set<ServiceEventKind>(['deploy_failed', 'replica_crashed', 'replica_out_of_memory'])

// What happened to the service lately, newest first: what people did, its deploys, and replicas that stopped
function Activity({ service }: { service: Service }) {
  const events = useQuery({ ...serviceEventsQuery(service.id), ...useLiveUpdates() })
  return (
    <section aria-labelledby="activity-heading" className="flex flex-col gap-3">
      <h3 id="activity-heading" className="text-sm font-medium">
        Activity
      </h3>
      {events.isError ? (
        <p className="text-sm text-muted-foreground">Velrod couldn't load what happened. It tries again in a few seconds.</p>
      ) : !events.data ? (
        <p className="text-sm text-muted-foreground">Loading what happened…</p>
      ) : events.data.length === 0 ? (
        <p className="text-sm text-pretty text-muted-foreground">
          Nothing yet. Deploys, restarts, stops and replicas that stop on their own show here, for 30 days.
        </p>
      ) : (
        <ol className="flex flex-col">
          {events.data.map((e) => {
            const Icon = eventIcons[e.kind]
            return (
              <li key={e.id} className="flex gap-3 border-b py-2 text-sm last:border-b-0">
                <Icon
                  aria-hidden="true"
                  className={cn('mt-0.5 size-4 shrink-0', troubles.has(e.kind) ? 'text-destructive' : 'text-muted-foreground')}
                />
                <div className="flex min-w-0 flex-col gap-0.5">
                  <p className="text-pretty wrap-anywhere">{e.message}</p>
                  <p className="text-xs text-muted-foreground">
                    <time dateTime={e.at} title={finishedFormat.format(new Date(e.at))}>
                      {ago(e.at)}
                    </time>
                    {e.actor ? ` by ${e.actor}` : null}
                  </p>
                </div>
              </li>
            )
          })}
        </ol>
      )}
    </section>
  )
}

// Where a port open on every node is reached, at each of the cluster's nodes
function NodePorts({ service: s, nodes }: { service: Service; nodes: NodeSummary[] }) {
  const ports = s.live?.nodePorts ?? []
  if (ports.length === 0) return null
  return (
    <section aria-labelledby="node-ports-heading" className="flex flex-col gap-2">
      <h3 id="node-ports-heading" className="text-sm font-medium">
        Open on every node
      </h3>
      <ul className="flex flex-col gap-1.5 text-sm">
        {ports.map((p) => (
          <li key={p.port} className="flex flex-col gap-0.5">
            <span>
              Port {p.port}, at port {p.nodePort} of each node:
            </span>
            <span className="flex flex-wrap gap-x-3 gap-y-1">
              {nodes.map(({ node }) => {
                const url = `http://${node.address.includes(':') ? `[${node.address}]` : node.address}:${p.nodePort}`
                return (
                  <a key={node.id} href={url} className={`${textLink(true)} font-mono text-xs`}>
                    {url.replace('http://', '')}
                  </a>
                )
              })}
            </span>
          </li>
        ))}
      </ul>
    </section>
  )
}

// What the service's replicas used, over a range of its own
function ServiceMetrics({ project, service }: { project: Project; service: Service }) {
  const [range, setRange] = useState<MetricsRange>('1h')
  const metrics = useQuery({ ...workloadMetricsQuery(project.environment.clusterId, range), ...useLiveUpdates() })
  return (
    <div className="@container flex flex-col gap-4 px-4 py-3">
      <RangePicker value={range} onChange={setRange} />
      {metrics.isError ? (
        <p className="text-sm text-muted-foreground">Velrod couldn't load the readings. It tries again in a few seconds.</p>
      ) : null}
      <ServiceUsage service={service} namespace={project.environment.namespace} metrics={metrics.data} />
    </div>
  )
}

// What the service's replicas print, live, in the panel's height
function ServiceLogs({ project, service }: { project: Project; service: Service }) {
  const { data: services } = useSuspenseQuery(servicesQuery(project.id))
  return (
    <div className="flex h-[calc(100dvh-11rem)] min-h-80 flex-col">
      <AppLogs projectId={project.id} services={services} service={service.id} label={`${service.name}'s logs`} />
    </div>
  )
}
