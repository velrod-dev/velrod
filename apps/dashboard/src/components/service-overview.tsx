import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import {
  BanIcon,
  CirclePlayIcon,
  CircleStopIcon,
  CircleXIcon,
  RefreshCwIcon,
  RocketIcon,
  TriangleAlertIcon,
  type LucideIcon,
} from 'lucide-react'
import { useState, type ReactNode } from 'react'
import type { NodeSummary, Project, ReplicaStop, Service, ServiceEventKind } from '@/api/api.gen'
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
import { useServiceActions } from '@/components/service-actions'
import { ServiceDomains } from '@/components/service-domains'
import { VariablesProblem } from '@/components/service-variables'
import { ServiceVolumes } from '@/components/service-volumes'
import { Facts } from '@/components/status'
import { Button } from '@/components/ui/button'
import { TableHead, TableRow } from '@/components/ui/table'
import { useAllowed } from '@/hooks/use-allowed'
import { ago, dayFormat, finishedFormat } from '@/lib/format'
import { useLiveUpdates } from '@/lib/metrics'
import { privateAddress, runningSettings, serviceEventsQuery, servicesQuery, serviceState, shortImage, stopped, usersOf } from '@/lib/services'
import { textLink } from '@/lib/styles'
import { cn } from '@/lib/utils'

// How the service is: its state with why, what it can do, where it's reached, what runs, each replica, and what happened
export function ServiceOverview({ project, service: s, nodes }: { project: Project; service: Service; nodes: NodeSummary[] }) {
  const state = serviceState(s)
  const address = privateAddress(s)
  const live = s.live
  const settings = runningSettings(s)
  const { data: services = [] } = useQuery(servicesQuery(project.id))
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
    // As the lines on the canvas have it, by name however many there are
    ...linked('Uses', services.filter((o) => s.uses.includes(o.id))),
    ...linked('Used by', usersOf(s, services)),
    {
      term: 'Image',
      value: live?.image ? (
        <span className="font-mono text-xs wrap-anywhere" title={live.image}>
          {shortImage(live.image)}
          <span className="text-muted-foreground"> at {live.image.split('@')[1]?.slice(0, 19)}</span>
        </span>
      ) : (
        <span className="font-mono text-xs wrap-anywhere">{shortImage(settings.image)}</span>
      ),
    },
    {
      term: 'Size',
      value: `${settings.cpu} millicores, ${settings.memory} MiB`,
    },
    ...(settings.start
      ? [
          {
            term: 'Start command',
            value: <span className="font-mono text-xs wrap-anywhere">{settings.start}</span>,
          },
        ]
      : []),
    ...(settings.preDeploy
      ? [
          {
            term: 'Before each deploy',
            value: <span className="font-mono text-xs wrap-anywhere">{settings.preDeploy}</span>,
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
        <p className="text-sm text-pretty wrap-anywhere text-muted-foreground">
          {s.stagedReason ?? "Its settings have changes that aren't deployed."} Until it's deployed, what runs is v{s.live.number}'s.
        </p>
      ) : null}
      <VariablesProblem service={s} />
      <ServiceDomains project={project} service={s} />
      <ServiceVolumes project={project} service={s} />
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
            {stopped(s) ? 'None: it runs none while stopped.' : 'None running.'}
          </p>
        )}
      </section>
      <Activity service={s} />
    </div>
  )
}

// A fact that names services, each a link to it, or none without any
const linked = (term: string, services: Service[]) =>
  services.length === 0
    ? []
    : [
        {
          term,
          value: (
            <ul className="flex flex-col gap-1">
              {services.map((o) => (
                <li key={o.id}>
                  <Link to="/projects/$projectId" params={{ projectId: o.projectId }} search={{ service: o.id }} className={cn(textLink(true), 'wrap-anywhere')}>
                    {o.name}
                  </Link>
                </li>
              ))}
            </ul>
          ),
        },
      ]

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
