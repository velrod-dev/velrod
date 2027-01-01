import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import type { ReactNode } from 'react'
import type { NodeSummary, Project, ReplicaStop, Service } from '@/api/api.gen'
import { BucketConnect } from '@/components/bucket-connect'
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
import { ServiceActivity } from '@/components/service-activity'
import { ServiceConnect } from '@/components/service-connect'
import { ServiceDomains } from '@/components/service-domains'
import { VariablesProblem } from '@/components/service-variables'
import { Facts } from '@/components/status'
import { Button } from '@/components/ui/button'
import { TableHead, TableRow } from '@/components/ui/table'
import { useAllowed } from '@/hooks/use-allowed'
import { useNotice } from '@/hooks/use-notice'
import { bucketHolds } from '@/lib/buckets'
import { ago, dayFormat } from '@/lib/format'
import { privateAddress, runningSettings, serviceBusy, servicesQuery, serviceState, shortImage, stopped, usersOf } from '@/lib/services'
import { formatCpu, formatMemory } from '@/lib/sizes'
import { textLink } from '@/lib/styles'
import { templated } from '@/lib/templates'
import { cn } from '@/lib/utils'
import { heldBy, volumeSection } from '@/lib/volumes'

// How the service is: its state with why, what it can do, where it's reached, what runs, each replica, and what happened
export function ServiceOverview({ project, service: s, nodes }: { project: Project; service: Service; nodes: NodeSummary[] }) {
  const state = serviceState(s)
  const address = privateAddress(s)
  const live = s.live
  const settings = runningSettings(s)
  const { data: services = [] } = useQuery(servicesQuery(project.id))
  const facts: { term: string; value: ReactNode }[] = [
    ...(s.database ? [{ term: 'Database type', value: `${s.database.kind} ${s.database.version}` }] : []),
    ...(s.bucket ? [{ term: 'Holds', value: bucketHolds(s, s.bucket) }] : []),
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
        <span className="font-mono text-xs wrap-anywhere">{shortImage(settings.image) || <span className="font-sans text-sm text-muted-foreground">None yet</span>}</span>
      ),
    },
    {
      term: 'Size',
      value: `${formatCpu(settings.cpu)}, ${formatMemory(settings.memory)}`,
    },
    ...volumes(s),
    ...command('Start command', templated(s) ? undefined : settings.start),
    ...command('Before each deploy', settings.preDeploy),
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
          {s.stagedReason ?? "It has changes that aren't deployed."} Until they are, what runs is v{s.live.number}'s.
        </p>
      ) : null}
      <VariablesProblem service={s} />
      {s.database ? <ServiceConnect project={project} service={s} database={s.database} /> : null}
      {s.bucket ? <BucketConnect project={project} service={s} bucket={s.bucket} /> : null}
      {/* Visitors reach domains over HTTP, which no database speaks */}
      {s.database ? null : <ServiceDomains project={project} service={s} />}
      <Facts facts={facts} />
      {s.database ? null : <NodePorts service={s} nodes={nodes} />}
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
      <ServiceActivity service={s} />
    </div>
  )
}

// A fact that's a command, or none without one
const command = (term: string, value?: string) =>
  value ? [{ term, value: <span className="font-mono text-xs wrap-anywhere">{value}</span> }] : []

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

// A fact for what it keeps: each volume, with a link to its card on the Volumes tab, or none without any
const volumes = (s: Service) =>
  s.volumes.length === 0
    ? []
    : [
        {
          term: s.volumes.length === 1 ? 'Volume' : 'Volumes',
          value: (
            <ul className="flex flex-col gap-1">
              {s.volumes.map((v) => (
                <li key={v.id} className="wrap-anywhere">
                  <Link
                    to="/projects/$projectId"
                    params={{ projectId: s.projectId }}
                    search={(prev) => ({ ...prev, tab: 'volumes' as const })}
                    hash={volumeSection(v)}
                    className={textLink(true)}
                  >
                    {v.name}
                  </Link>
                  <span className="text-muted-foreground">: {heldBy(s, v)}</span>
                </li>
              ))}
            </ul>
          ),
        },
      ]

// What runs of the service: restarting, stopping or starting it, or cancelling its deploy, for those who may deploy
function Operations({ project, service }: { project: Project; service: Service }) {
  const [notice, setNotice] = useNotice(serviceBusy(service))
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
