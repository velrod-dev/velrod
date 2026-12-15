import { useSuspenseQuery } from '@tanstack/react-query'
import { Link, createFileRoute } from '@tanstack/react-router'
import { CircleCheckIcon, CircleXIcon, TriangleAlertIcon } from 'lucide-react'
import type { ReactNode } from 'react'
import type { ClusterSummary, Overview as OverviewData } from '@/api/api.gen'
import {
  DataTable,
  DataTableBody,
  DataTableCell,
  DataTableHeader,
  DataTableRow,
  DataTableRowHeader,
} from '@/components/data-table'
import { LoadError } from '@/components/load-error'
import { Trend } from '@/components/sparkline'
import { TableHead, TableRow } from '@/components/ui/table'
import { formatBytes, formatCores, ofTotal, overviewQuery, stepValues, useReadInterval } from '@/lib/metrics'
import { EmptyClusters } from '@/routes/_signed-in/clusters'

// The home page: every cluster at a glance, with what needs attention first
export const Route = createFileRoute('/_signed-in/')({
  staticData: { title: 'Overview', live: true },
  head: () => ({ meta: [{ title: 'Overview | Velrod' }] }),
  loader: ({ context }) => context.queryClient.query(overviewQuery()),
  errorComponent: ({ error }) => <LoadError title="Couldn't load the overview." error={error} />,
  component: Overview,
})

function Overview() {
  const { data } = useSuspenseQuery({ ...overviewQuery(), refetchInterval: useReadInterval() })
  if (data.clusters.length === 0) return <EmptyClusters />
  const attention = data.clusters.flatMap(troubles)
  return (
    <div className="flex flex-col gap-6">
      {attention.length > 0 ? <Attention items={attention} /> : null}
      <Clusters overview={data} />
    </div>
  )
}

type Trouble = { cluster: ClusterSummary; severe: boolean; text: string }

// What's wrong with a cluster Velrod reads, worst first: it can't read it, its control plane or nodes aren't ready, or
// its workloads aren't
function troubles(c: ClusterSummary): Trouble[] {
  if (!c.collected) return []
  if (c.problem) return [{ cluster: c, severe: true, text: c.problem }]
  const list: Trouble[] = []
  if (c.controlPlaneReady === false) list.push({ cluster: c, severe: true, text: "Its control plane isn't ready." })
  const nodesDown = c.nodesReady === undefined ? 0 : c.nodes - c.nodesReady
  if (nodesDown > 0) {
    list.push({ cluster: c, severe: true, text: nodesDown === 1 ? `1 of ${c.nodes} nodes isn't ready.` : `${nodesDown} of ${c.nodes} nodes aren't ready.` })
  }
  const workloadsDown = (c.workloads ?? 0) - (c.workloadsReady ?? 0)
  if (workloadsDown > 0) {
    list.push({
      cluster: c,
      severe: false,
      text: workloadsDown === 1 ? `1 of ${c.workloads} workloads isn't ready.` : `${workloadsDown} of ${c.workloads} workloads aren't ready.`,
    })
  }
  return list
}

function Attention({ items }: { items: Trouble[] }) {
  return (
    <section aria-labelledby="attention-heading" className="flex flex-col gap-2 rounded-lg border p-4">
      <h2 id="attention-heading" className="text-sm font-medium">
        Needs attention
      </h2>
      <ul className="flex flex-col gap-2 text-sm">
        {items.map((t, i) => (
          <li key={`${t.cluster.id}/${i}`} className="flex items-start gap-1.5">
            {t.severe ? (
              <CircleXIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-destructive" />
            ) : (
              <TriangleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-warning" />
            )}
            <p className="min-w-0">
              <Link to="/clusters/$clusterId" params={{ clusterId: t.cluster.id }} className="font-medium underline-offset-4 hover:underline">
                {t.cluster.name}
              </Link>
              : <span className="text-muted-foreground">{t.text}</span>
            </p>
          </li>
        ))}
      </ul>
    </section>
  )
}

function Clusters({ overview }: { overview: OverviewData }) {
  return (
    <section aria-labelledby="clusters-heading" className="flex flex-col gap-3">
      <div className="flex flex-col gap-1">
        <h2 id="clusters-heading" className="text-sm font-medium">
          Clusters
        </h2>
        <p className="text-sm text-muted-foreground">The CPU and memory lines add up each cluster's nodes over the last hour.</p>
      </div>
      <DataTable caption="Each cluster, with its nodes' CPU and memory together over the last hour">
        <DataTableHeader>
          <TableRow>
            <TableHead scope="col" className="px-4">
              Cluster
            </TableHead>
            <TableHead scope="col">Status</TableHead>
            <TableHead scope="col">Nodes</TableHead>
            <TableHead scope="col">Workloads</TableHead>
            <TableHead scope="col">CPU</TableHead>
            <TableHead scope="col">Memory</TableHead>
            <TableHead scope="col">Warnings</TableHead>
          </TableRow>
        </DataTableHeader>
        <DataTableBody>
          {overview.clusters.map((c) => {
            const last = c.points.at(-1)
            const read = c.readAt !== undefined
            return (
              <DataTableRow key={c.id}>
                <DataTableRowHeader>
                  <Link to="/clusters/$clusterId" params={{ clusterId: c.id }} className="underline-offset-4 hover:underline">
                    {c.name}
                  </Link>
                </DataTableRowHeader>
                <DataTableCell label="Status">
                  <Status cluster={c} />
                </DataTableCell>
                <DataTableCell label="Nodes" className="tabular-nums">
                  {read && c.nodesReady !== undefined ? `${c.nodesReady} of ${c.nodes} ready` : c.nodes}
                </DataTableCell>
                <DataTableCell label="Workloads" className="tabular-nums">
                  {c.workloads === undefined ? <Muted>Not read</Muted> : `${c.workloadsReady} of ${c.workloads} ready`}
                </DataTableCell>
                <DataTableCell label="CPU">
                  {read || c.collected ? (
                    <Trend
                      values={stepValues(overview, c.points, (p) => p.cpuCores)}
                      max={c.cpuCapacity}
                      text={ofTotal(last?.cpuCores, c.cpuCapacity, formatCores, ' cores')}
                    />
                  ) : (
                    <Muted>Not read</Muted>
                  )}
                </DataTableCell>
                <DataTableCell label="Memory">
                  {read || c.collected ? (
                    <Trend
                      values={stepValues(overview, c.points, (p) => p.memory)}
                      max={c.memoryCapacity}
                      text={ofTotal(last?.memory, c.memoryCapacity, formatBytes)}
                    />
                  ) : (
                    <Muted>Not read</Muted>
                  )}
                </DataTableCell>
                <DataTableCell label="Warnings" className="tabular-nums">
                  {c.warnings === undefined ? <Muted>Not read</Muted> : c.warnings}
                </DataTableCell>
              </DataTableRow>
            )
          })}
        </DataTableBody>
      </DataTable>
    </section>
  )
}

function Muted({ children }: { children: ReactNode }) {
  return <span className="text-muted-foreground">{children}</span>
}

// How the cluster is, in a word or two, with an icon that never says it alone
function Status({ cluster: c }: { cluster: ClusterSummary }) {
  const row = (icon: ReactNode, text: string) => (
    <span className="flex items-center gap-1.5 @max-xl:justify-end">
      {icon}
      {text}
    </span>
  )
  const bad = <CircleXIcon aria-hidden="true" className="size-4 shrink-0 text-destructive" />
  if (c.deleting) return <Muted>Deleting</Muted>
  if (!c.setUp) return <Muted>Not set up</Muted>
  if (c.problem) return row(bad, "Can't read it")
  if (!c.readAt) return <Muted>Not read yet</Muted>
  if (c.controlPlaneReady === false) return row(bad, 'Control plane not ready')
  if (c.nodesReady !== undefined && c.nodesReady < c.nodes) return row(bad, 'Nodes not ready')
  if ((c.workloadsReady ?? 0) < (c.workloads ?? 0)) {
    return row(<TriangleAlertIcon aria-hidden="true" className="size-4 shrink-0 text-warning" />, 'Workloads not ready')
  }
  return row(<CircleCheckIcon aria-hidden="true" className="size-4 shrink-0 text-success" />, 'Ready')
}
