import { useSuspenseQuery } from '@tanstack/react-query'
import { Link, createFileRoute } from '@tanstack/react-router'
import { PlusIcon, SearchIcon, ServerIcon } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import type { NodeRole, NodeSummary } from '@/api/api.gen'
import {
  DataTable,
  DataTableBody,
  DataTableCell,
  DataTableHeader,
  DataTableRow,
  DataTableRowHeader,
  SortableHead,
} from '@/components/data-table'
import { LoadError } from '@/components/load-error'
import { NodeLink } from '@/components/node-links'
import { PodsCell, UsageCell } from '@/components/node-usage'
import { Notice } from '@/components/notice'
import { Operate } from '@/components/operate'
import { PageBody } from '@/components/page-body'
import { NodeMenu, type RemovalHandlers } from '@/components/remove-node'
import { StateBadge } from '@/components/state-badge'
import { Button, buttonVariants } from '@/components/ui/button'
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from '@/components/ui/empty'
import { Input } from '@/components/ui/input'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { TableHead, TableRow } from '@/components/ui/table'
import { useAllowed } from '@/hooks/use-allowed'
import { useSearchWriter } from '@/hooks/use-search-writer'
import { plural } from '@/lib/clusters'
import { nodesQuery, useLiveUpdates } from '@/lib/metrics'
import { roleLabels } from '@/lib/nodes'
import { lifecycleState, nodeState, type Tone } from '@/lib/states'
import { cpuUsage, diskUsage, memoryUsage, usageShare } from '@/lib/usage'

// The columns the table sorts by, with their headers
const sorts = { name: 'Name', cluster: 'Cluster', status: 'Status', cpu: 'CPU', memory: 'Memory', disk: 'Disk', pods: 'Pods', kubelet: 'Kubelet' }
type Sort = keyof typeof sorts

// Which nodes the status filter keeps, by their state's tone
type StateFilter = 'attention' | 'ready' | 'busy'
const stateFilters: Record<StateFilter, Tone[]> = { attention: ['bad', 'warning'], ready: ['ok'], busy: ['busy'] }

type NodesSearch = {
  q?: string
  cluster?: string
  role?: NodeRole
  state?: StateFilter
  sort?: Sort
  // Ascending unless it says otherwise
  dir?: 'desc'
  // Set after adding a node, or when its page sees it removed, to confirm it on the list
  added?: string
  removed?: string
}

// The router reads text like 22 as a number, so a search for it comes back as one
const text = (value: unknown) => (typeof value === 'string' && value !== '' ? value : typeof value === 'number' ? String(value) : undefined)
const oneOf = <K extends string>(keys: Record<K, unknown>, value: unknown) => (typeof value === 'string' && Object.hasOwn(keys, value) ? (value as K) : undefined)

// Every node of every cluster: how each is, what it uses now, and what runs it, to find one, or compare them
export const Route = createFileRoute('/_signed-in/nodes/')({
  staticData: { title: 'Nodes', fill: true, live: true },
  head: () => ({ meta: [{ title: 'Nodes | Velrod' }] }),
  validateSearch: (search: Record<string, unknown>): NodesSearch => ({
    q: text(search.q),
    cluster: text(search.cluster),
    role: oneOf(roleLabels, search.role),
    state: oneOf(stateFilters, search.state),
    sort: oneOf(sorts, search.sort),
    dir: search.dir === 'desc' ? 'desc' : undefined,
    added: text(search.added),
    removed: text(search.removed),
  }),
  loader: ({ context }) => context.queryClient.query(nodesQuery()),
  // The page fills the panel, so the error screen brings the padding other pages get from the layout
  errorComponent: ({ error }) => (
    <PageBody>
      <LoadError title="Couldn't load the nodes." error={error} />
    </PageBody>
  ),
  component: NodesPage,
})

// How often the list asks again while something runs on a node: its checks, setup, upgrade, rollback or removal
const busyPoll = 3000

const busy = (s: NodeSummary) => lifecycleState(s.node).tone === 'busy'

const removingNodes = (nodes: NodeSummary[]) => new Map(nodes.filter((s) => s.node.removing).map((s) => [s.node.id, s.node.name]))

function NodesPage() {
  const { added, removed } = Route.useSearch()
  const live = useLiveUpdates()
  const { data: nodes } = useSuspenseQuery({
    ...nodesQuery(),
    ...live,
    refetchInterval: (query) => live.refetchInterval && (query.state.data?.some(busy) ? busyPoll : live.refetchInterval),
  })
  const [notice, setNotice] = useState(added ? `Added ${added}.` : removed ? `Removed ${removed}.` : '')
  // The notice leaves the URL once shown, so reloading the page doesn't say it again
  const navigate = Route.useNavigate()
  useEffect(() => {
    if (added || removed) void navigate({ search: (s) => ({ ...s, added: undefined, removed: undefined }), replace: true })
  }, [added, removed, navigate])

  // A node that was being removed has gone, or stayed because rolling it back failed
  const removing = useRef(removingNodes(nodes))
  const handlers: RemovalHandlers = {
    onRemoved: (node) => setNotice(`Removed ${node.name}.`),
    onRemoving: (node) => {
      // Followed from now, as a node with little to undo can be gone before the list sees it removing
      removing.current.set(node.id, node.name)
      setNotice(`Removing ${node.name}: Velrod rolls it back first. Its page shows how that goes.`)
    },
  }
  useEffect(() => {
    const byId = new Map(nodes.map((s) => [s.node.id, s.node]))
    for (const [id, name] of removing.current) {
      const now = byId.get(id)
      if (!now) setNotice(`Removed ${name}.`)
      else if (!now.removing) setNotice(`${name} isn't removed: rolling it back failed. Its page says why.`)
    }
    removing.current = removingNodes(nodes)
  }, [nodes])

  // Every cluster has a control plane, so no nodes means no clusters
  return (
    <div className="flex flex-col gap-4 px-4 py-5">
      <Notice message={notice} />
      {nodes.length === 0 ? <EmptyNodes /> : <NodeList nodes={nodes} handlers={handlers} />}
    </div>
  )
}

function EmptyNodes() {
  return (
    <Empty className="border border-dashed">
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <ServerIcon aria-hidden="true" />
        </EmptyMedia>
        <EmptyTitle>
          <h2>No nodes yet</h2>
        </EmptyTitle>
        <EmptyDescription>
          Nodes belong to clusters. Create a cluster with its control plane and workers, or connect one you already run, from the
          Clusters page; more workers can then join it here. Velrod reaches every node over SSH.
        </EmptyDescription>
      </EmptyHeader>
      <EmptyContent>
        <Link to="/clusters" className={buttonVariants()}>
          Go to clusters
        </Link>
      </EmptyContent>
    </Empty>
  )
}

const collator = new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' })

// Worst first, as the status column sorts ascending
const severity: Record<Tone, number> = { bad: 0, warning: 1, busy: 2, idle: 3, ok: 4 }

const sortValues: Record<Sort, (s: NodeSummary) => string | number | undefined> = {
  name: (s) => s.node.name,
  cluster: (s) => s.node.clusterName,
  status: (s) => severity[nodeState(s.node, s.health).tone],
  cpu: (s) => usageShare(cpuUsage(s)),
  memory: (s) => usageShare(memoryUsage(s)),
  disk: (s) => usageShare(diskUsage(s)),
  pods: (s) => s.pods,
  kubelet: (s) => s.health.kubernetes?.kubeletVersion,
}

// The nodes in the order asked for, or as the API lists them, by cluster with control planes first. A node without a
// value, as one Velrod can't read, goes last either way; ties keep that order.
function ordered(nodes: NodeSummary[], sort: Sort | undefined, dir: NodesSearch['dir']) {
  if (!sort) return nodes
  const value = sortValues[sort]
  const factor = dir === 'desc' ? -1 : 1
  return nodes.toSorted((a, b) => {
    const x = value(a)
    const y = value(b)
    if (x === undefined || y === undefined) return x === y ? 0 : x === undefined ? 1 : -1
    return factor * (typeof x === 'number' && typeof y === 'number' ? x - y : collator.compare(String(x), String(y)))
  })
}

function matches(s: NodeSummary, { q, cluster, role, state }: NodesSearch) {
  const query = q?.trim().toLowerCase()
  return (
    (!query || s.node.name.toLowerCase().includes(query) || s.node.address.toLowerCase().includes(query)) &&
    (!cluster || s.node.clusterId === cluster) &&
    (!role || s.node.role === role) &&
    (!state || stateFilters[state].includes(nodeState(s.node, s.health).tone))
  )
}

function NodeList({ nodes, handlers }: { nodes: NodeSummary[]; handlers: RemovalHandlers }) {
  const search = Route.useSearch()
  const navigate = Route.useNavigate()
  const shown = ordered(
    nodes.filter((s) => matches(s, search)),
    search.sort,
    search.dir,
  )
  const filtered = shown.length < nodes.length
  // The first press sorts a column ascending, each again the other way
  const sortBy = (sort: Sort) =>
    void navigate({ search: (s) => ({ ...s, sort, dir: s.sort === sort && s.dir !== 'desc' ? 'desc' : undefined }), replace: true, resetScroll: false })
  const sorted = (sort: Sort) => (search.sort === sort ? (search.dir === 'desc' ? 'descending' : 'ascending') : undefined)
  // A viewer has no actions, so no column for them either
  const operate = useAllowed('operate')

  return (
    <>
      <div className="flex flex-wrap items-center gap-x-4 gap-y-3">
        <Filters nodes={nodes} />
        <Operate>
          {/* A cluster filtered to is the one the node joins, so the form opens on the node's own step */}
          <Link
            to="/nodes/new"
            search={search.cluster ? { clusterId: search.cluster, step: 'node' } : {}}
            className={buttonVariants({ className: 'ms-auto' })}
          >
            <PlusIcon aria-hidden="true" />
            Add node
          </Link>
        </Operate>
      </div>
      <p role="status" className="text-sm text-muted-foreground">
        {filtered ? `${shown.length} of ${plural(nodes.length, 'node', 'nodes')}` : plural(nodes.length, 'node', 'nodes')}
      </p>
      {/* Said once a sort is chosen; the headers' aria-sort say it from then on */}
      <p role="status" className="sr-only">
        {search.sort ? `Sorted by ${sorts[search.sort]}, ${sorted(search.sort)}` : ''}
      </p>
      {shown.length === 0 ? (
        <div className="flex flex-col items-start gap-3 rounded-lg border border-dashed px-4 py-6 text-sm">
          <p className="text-muted-foreground">No node matches these filters.</p>
          <Button variant="outline" size="sm" onClick={() => void navigate({ search: (s) => ({ sort: s.sort, dir: s.dir }), replace: true })}>
            Clear filters
          </Button>
        </div>
      ) : (
        <DataTable caption="Every node, with how it is, what it uses now and what runs it">
          <DataTableHeader>
            <TableRow>
              <SortableHead sorted={sorted('name')} onSort={() => sortBy('name')} className="[&>button]:px-4">
                {sorts.name}
              </SortableHead>
              <SortableHead sorted={sorted('cluster')} onSort={() => sortBy('cluster')}>
                {sorts.cluster}
              </SortableHead>
              <TableHead scope="col">Role</TableHead>
              {(['status', 'cpu', 'memory', 'disk', 'pods', 'kubelet'] as const).map((sort) => (
                <SortableHead key={sort} sorted={sorted(sort)} onSort={() => sortBy(sort)}>
                  {sorts[sort]}
                </SortableHead>
              ))}
              {operate ? (
                <TableHead scope="col" className="w-16 px-4">
                  <span className="sr-only">Actions</span>
                </TableHead>
              ) : null}
            </TableRow>
          </DataTableHeader>
          <DataTableBody>
            {shown.map((s) => (
              <NodeRow key={s.node.id} summary={s} operate={operate} handlers={handlers} />
            ))}
          </DataTableBody>
        </DataTable>
      )}
    </>
  )
}

function NodeRow({ summary: s, operate, handlers }: { summary: NodeSummary; operate: boolean; handlers: RemovalHandlers }) {
  const k = s.health.kubernetes
  return (
    <DataTableRow>
      <DataTableRowHeader>
        <span className="flex flex-col gap-0.5 @max-xl:flex-row @max-xl:flex-wrap @max-xl:gap-x-2">
          <NodeLink node={s.node} />
          <span className="font-mono text-xs font-normal text-muted-foreground">{s.node.address}</span>
        </span>
      </DataTableRowHeader>
      <DataTableCell label="Cluster">
        <Link
          to="/clusters/$clusterId"
          params={{ clusterId: s.node.clusterId }}
          className="rounded-sm underline-offset-4 outline-hidden hover:underline focus-visible:ring-3 focus-visible:ring-ring"
        >
          {s.node.clusterName}
        </Link>
      </DataTableCell>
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
      <DataTableCell label="Kubelet">
        {k ? (
          <span className="flex flex-col gap-0.5 @max-xl:items-end">
            <span className="tabular-nums">{k.kubeletVersion}</span>
            <span className="text-xs whitespace-normal text-muted-foreground">{k.osImage}</span>
          </span>
        ) : (
          <span className="text-muted-foreground">No reading</span>
        )}
      </DataTableCell>
      {/* The control plane goes only with its cluster, and a node only once nothing runs on it */}
      {operate ? (
        // A card leaves out the row of a node with no actions
        <DataTableCell label="Actions" className="px-4 py-1 text-end @max-xl:py-1 @max-xl:empty:hidden">
          {s.node.role === 'worker' && !busy(s) ? <NodeMenu node={s.node} {...handlers} /> : null}
        </DataTableCell>
      ) : null}
    </DataTableRow>
  )
}

// The search and filters, kept in the URL: the search a moment after typing stops, each choice at once
function Filters({ nodes }: { nodes: NodeSummary[] }) {
  const search = Route.useSearch()
  const navigate = Route.useNavigate()
  const writeSearch = useSearchWriter()
  const [query, setQuery] = useState(search.q ?? '')
  // Clearing the filters, or going back, changes the search under the box, which then shows it
  const [urlQuery, setUrlQuery] = useState(search.q)
  if (urlQuery !== search.q) {
    setUrlQuery(search.q)
    if ((search.q ?? '') !== query.trim()) setQuery(search.q ?? '')
  }
  const choose = (change: Partial<NodesSearch>) => void navigate({ search: (s) => ({ ...s, ...change }), replace: true, resetScroll: false })
  const clusters = [...new Map(nodes.map((s) => [s.node.clusterId, s.node.clusterName]))]

  return (
    <search aria-label="Nodes" className="flex flex-wrap items-center gap-2">
      <div className="relative w-full sm:w-64">
        <SearchIcon aria-hidden="true" className="pointer-events-none absolute start-2.5 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" />
        <label htmlFor="node-search" className="sr-only">
          Search nodes
        </label>
        <Input
          id="node-search"
          type="search"
          placeholder="worker-1 or 10.0.0.12"
          autoComplete="off"
          value={query}
          onChange={(e) => {
            const value = e.currentTarget.value
            setQuery(value)
            writeSearch((s) => ({ ...s, q: value.trim() || undefined }))
          }}
          className="ps-8"
        />
      </div>
      <label htmlFor="node-cluster" className="sr-only">
        Cluster
      </label>
      <NativeSelect id="node-cluster" value={search.cluster ?? ''} onChange={(e) => choose({ cluster: e.currentTarget.value || undefined })}>
        <NativeSelectOption value="">All clusters</NativeSelectOption>
        {clusters.map(([id, name]) => (
          <NativeSelectOption key={id} value={id}>
            {name}
          </NativeSelectOption>
        ))}
      </NativeSelect>
      <label htmlFor="node-role" className="sr-only">
        Role
      </label>
      <NativeSelect id="node-role" value={search.role ?? ''} onChange={(e) => choose({ role: oneOf(roleLabels, e.currentTarget.value) })}>
        <NativeSelectOption value="">All roles</NativeSelectOption>
        <NativeSelectOption value="control-plane">Control planes</NativeSelectOption>
        <NativeSelectOption value="worker">Workers</NativeSelectOption>
      </NativeSelect>
      <label htmlFor="node-state" className="sr-only">
        Status
      </label>
      <NativeSelect id="node-state" value={search.state ?? ''} onChange={(e) => choose({ state: oneOf(stateFilters, e.currentTarget.value) })}>
        <NativeSelectOption value="">Any status</NativeSelectOption>
        <NativeSelectOption value="attention">Needs attention</NativeSelectOption>
        <NativeSelectOption value="ready">Ready</NativeSelectOption>
        <NativeSelectOption value="busy">In progress</NativeSelectOption>
      </NativeSelect>
    </search>
  )
}
