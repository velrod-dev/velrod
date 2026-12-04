import { useQueryClient, useSuspenseQuery } from '@tanstack/react-query'
import { createFileRoute, notFound } from '@tanstack/react-router'
import { ChevronRightIcon, CircleCheckIcon, CircleXIcon, ClockIcon, DownloadIcon, LoaderCircleIcon, SearchIcon, TriangleAlertIcon } from 'lucide-react'
import { useEffect, useRef, useState, type ReactNode, type Ref } from 'react'
import {
  getGetClusterSuspenseQueryOptions,
  useStartPrecheck,
  type Cluster,
  type PrecheckLogLine,
  type PrecheckRun,
  type PrecheckRunStatus,
} from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'
import { CopyButton } from '@/components/copy-button'
import { FormErrors } from '@/components/form-field'
import { LoadError } from '@/components/load-error'
import { LogTable } from '@/components/log-table'
import { PageBody } from '@/components/page-body'
import { ResolveIssues } from '@/components/resolve-issues'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { useRunLog, type LogConnection } from '@/hooks/use-run-log'
import { cniLabels, nodeSummary, plural, runtimeLabels } from '@/lib/clusters'
import { downloadText, formatOffset, logsAsText, matchesFilter, type LogRow } from '@/lib/logs'
import { isFinished, issuesByNode, latestPrecheckQuery, tally, type Tally } from '@/lib/prechecks'
import { cn } from '@/lib/utils'

export const Route = createFileRoute('/clusters/$clusterId')({
  staticData: { fill: true },
  loader: async ({ context: { queryClient }, params: { clusterId } }) => {
    const [res] = await Promise.all([
      queryClient.query(getGetClusterSuspenseQueryOptions(clusterId)).catch((err: unknown) => {
        if (err instanceof ApiError && err.status === 404) throw notFound()
        throw err
      }),
      queryClient.query(latestPrecheckQuery(clusterId)),
    ])
    // The page's h1, which the root layout reads
    return { title: successData(res).name }
  },
  head: ({ loaderData }) => ({ meta: [{ title: `${loaderData?.title ?? 'Cluster'} | Velrod` }] }),
  // The page fills the panel, so its error screen brings the padding other pages get from the layout
  errorComponent: ({ error }) => (
    <PageBody>
      <LoadError title="Couldn't load the cluster." error={error} />
    </PageBody>
  ),
  component: ClusterPage,
})

function ClusterPage() {
  const { clusterId } = Route.useParams()
  const { data: cluster } = useSuspenseQuery({ ...getGetClusterSuspenseQueryOptions(clusterId), select: successData })
  const { data: run } = useSuspenseQuery(latestPrecheckQuery(clusterId))
  // Set when the person starts a run, so its status takes focus from the button that disappears
  const [focusNewRun, setFocusNewRun] = useState(false)
  // Kept here, so a folded status stays folded through the next run
  const [statusOpen, setStatusOpen] = useState(true)

  // The log takes whatever height the settings and the status leave
  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <Settings cluster={cluster} />
      <section aria-labelledby="checks-heading" className="flex min-h-0 flex-1 flex-col">
        {/* A run's status row shows this name, so the heading is only for screen readers then */}
        <h2 id="checks-heading" className={run ? 'sr-only' : 'px-4 pt-3 text-sm font-medium'}>
          Node checks
        </h2>
        {run ? (
          <RunView
            key={run.id}
            cluster={cluster}
            run={run}
            focusStatus={focusNewRun}
            onStarted={() => setFocusNewRun(true)}
            statusOpen={statusOpen}
            onStatusOpenChange={setStatusOpen}
          />
        ) : (
          <NotChecked cluster={cluster} onStarted={() => setFocusNewRun(true)} />
        )}
      </section>
    </div>
  )
}

function Settings({ cluster }: { cluster: Cluster }) {
  const rows: { term: string; value: ReactNode }[] = [
    { term: 'Kubernetes', value: cluster.kubernetesVersion },
    { term: 'Container runtime', value: runtimeLabels[cluster.containerRuntime] },
    { term: 'Pod network add-on', value: cniLabels[cluster.cni] },
    { term: 'Nodes', value: nodeSummary(cluster.nodes) },
    { term: 'Pod network', value: <Mono>{cluster.podNetworkCidr}</Mono> },
    { term: 'Service network', value: <Mono>{cluster.serviceCidr}</Mono> },
    { term: 'DNS domain', value: <Mono>{cluster.dnsDomain}</Mono> },
    {
      term: 'Workloads',
      value: cluster.scheduleOnControlPlane ? 'Allowed on the control plane' : 'Kept off the control plane',
    },
  ]
  const summary = [
    `Kubernetes ${cluster.kubernetesVersion}`,
    runtimeLabels[cluster.containerRuntime],
    cniLabels[cluster.cni],
    nodeSummary(cluster.nodes),
  ].join(' · ')
  // Closed to one line, so the log keeps the room
  return (
    <div className="shrink-0 border-b">
      <Fold label="Settings" summary={<span className="min-w-0 truncate text-muted-foreground">{summary}</span>}>
        <dl className="grid grid-cols-[repeat(auto-fit,minmax(11rem,1fr))] gap-x-6 gap-y-3 pt-1 text-sm">
          {rows.map(({ term, value }) => (
            <div key={term} className="flex min-w-0 flex-col gap-0.5">
              <dt className="text-muted-foreground">{term}</dt>
              <dd>{value}</dd>
            </div>
          ))}
        </dl>
      </Fold>
    </div>
  )
}

// A row that folds open below its one-line summary: a label, then what it holds in brief
function Fold({
  label,
  summary,
  open,
  onOpenChange,
  summaryRef,
  summaryClassName,
  children,
}: {
  label: string
  summary: ReactNode
  // Left out, the row folds on its own and starts closed
  open?: boolean
  onOpenChange?: (open: boolean) => void
  summaryRef?: Ref<HTMLElement>
  summaryClassName?: string
  children: ReactNode
}) {
  return (
    <details open={open} onToggle={(e) => onOpenChange?.(e.currentTarget.open)} className="group">
      <summary
        ref={summaryRef}
        className={cn(
          'flex cursor-pointer list-none items-start gap-1.5 px-4 py-2 text-sm outline-hidden focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset [&::-webkit-details-marker]:hidden',
          summaryClassName,
        )}
      >
        <ChevronRightIcon
          aria-hidden="true"
          className="mt-0.5 size-4 shrink-0 text-muted-foreground group-open:rotate-90 motion-safe:transition-[rotate]"
        />
        <span className="shrink-0 font-medium">{label}</span>
        {summary}
      </summary>
      {/* Lined up with the label, past the chevron */}
      <div className="pr-4 pb-3 pl-[2.375rem]">{children}</div>
    </details>
  )
}

const Mono = ({ children }: { children: ReactNode }) => (
  <span className="font-mono text-[0.8125rem] wrap-anywhere">{children}</span>
)

// Starting a run, or noticing one already started, both end on the run the API is working
function useCheckNodes(clusterId: string, onStarted: () => void) {
  const queryClient = useQueryClient()
  const start = useStartPrecheck()
  const [error, setError] = useState<string>()
  const { queryKey } = latestPrecheckQuery(clusterId)

  const checkNodes = () => {
    setError(undefined)
    start.mutate(
      { clusterId },
      {
        onSuccess: (res) => {
          onStarted()
          queryClient.setQueryData(queryKey, successData(res))
        },
        onError: (err) => {
          if (err instanceof ApiError && err.status === 409) {
            onStarted()
            void queryClient.invalidateQueries({ queryKey })
            return
          }
          setError(err.message)
        },
      },
    )
  }
  return { checkNodes, pending: start.isPending, error }
}

function NotChecked({ cluster, onStarted }: { cluster: Cluster; onStarted: () => void }) {
  const { checkNodes, pending, error } = useCheckNodes(cluster.id, onStarted)
  return (
    <div className="flex flex-col items-start gap-3 border-b px-4 pt-1 pb-4">
      <p className="text-sm text-muted-foreground">
        These nodes haven't been checked yet. Velrod logs in to each node over SSH and checks everything setup needs.
        The checks only read: they change nothing on the nodes.
      </p>
      <Button type="button" onClick={checkNodes} disabled={pending}>
        {pending ? 'Starting…' : 'Check nodes'}
      </Button>
      <FormErrors title="Couldn't start the checks." errors={error ? [error] : []} />
    </div>
  )
}

// The run as last fetched has the results, but the stream knows the status first
function displayStatus(fetched: PrecheckRunStatus, streamed: PrecheckRunStatus | undefined): PrecheckRunStatus {
  if (isFinished(fetched) || !streamed) return fetched
  // Finished on the stream while its results load: still running, for a moment
  return isFinished(streamed) ? 'running' : streamed
}

function RunView({
  cluster,
  run,
  focusStatus,
  onStarted,
  statusOpen,
  onStatusOpenChange,
}: {
  cluster: Cluster
  run: PrecheckRun
  focusStatus: boolean
  onStarted: () => void
  statusOpen: boolean
  onStatusOpenChange: (open: boolean) => void
}) {
  const queryClient = useQueryClient()
  const log = useRunLog(run.id, () => {
    void queryClient.invalidateQueries({ queryKey: latestPrecheckQuery(cluster.id).queryKey })
  })
  const status = displayStatus(run.status, log.status)
  const totals = tally(run.nodes.flatMap((n) => n.results))

  return (
    <>
      <RunStatus
        cluster={cluster}
        run={run}
        status={status}
        totals={totals}
        focus={focusStatus}
        onStarted={onStarted}
        open={statusOpen}
        onOpenChange={onStatusOpenChange}
      />
      <Announcement cluster={cluster} run={run} status={status} totals={totals} />
      <LogPanel cluster={cluster} run={run} lines={log.lines} connection={log.connection} status={status} />
    </>
  )
}

// "worker-1", "worker-1 and worker-2", or past three names "worker-1, worker-2, worker-3 and 4 more"
function nameList(names: string[]) {
  const shown = names.length > 3 ? [...names.slice(0, 3), `${names.length - 3} more`] : names
  return new Intl.ListFormat('en-GB', { type: 'conjunction' }).format(shown)
}

function duration(from: string, to: string) {
  const seconds = Math.round((Date.parse(to) - Date.parse(from)) / 1000)
  if (seconds < 1) return 'less than a second'
  if (seconds < 120) return plural(seconds, 'second', 'seconds')
  return plural(Math.round(seconds / 60), 'minute', 'minutes')
}

const finishedFormat = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' })

function RunStatus({
  cluster,
  run,
  status,
  totals,
  focus,
  onStarted,
  open,
  onOpenChange,
}: {
  cluster: Cluster
  run: PrecheckRun
  status: PrecheckRunStatus
  totals: Tally
  focus: boolean
  onStarted: () => void
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  const { checkNodes, pending, error } = useCheckNodes(cluster.id, onStarted)
  // Takes focus when a run starts from the button, which then goes away
  const summaryRef = useRef<HTMLElement>(null)
  useEffect(() => {
    if (focus) summaryRef.current?.focus()
  }, [focus])

  const failedIDs = new Set(run.nodes.filter((n) => n.results.some((r) => r.status === 'failed')).map((n) => n.nodeId))
  const failedNodes = cluster.nodes.filter((n) => failedIDs.has(n.id)).map((n) => n.name)
  const nodes = plural(cluster.nodes.length, 'node', 'nodes')
  let icon: ReactNode
  let title: string
  let text: string
  if (status === 'queued') {
    icon = <ClockIcon aria-hidden="true" className="size-4 text-muted-foreground" />
    title = 'Waiting for the worker'
    text = "The checks start once Velrod's worker picks them up. If they don't, make sure velrod worker is running."
  } else if (status === 'running' && run.fixes.length > 0) {
    icon = <LoaderCircleIcon aria-hidden="true" className="size-4 text-muted-foreground motion-safe:animate-spin" />
    title = `Running ${plural(run.fixes.length, 'fix', 'fixes')}, then checking ${nodes}`
    text = 'Velrod runs the fixes you allowed as root, waits for any node it restarts to come back, then checks every node again. A restart takes a minute or so.'
  } else if (status === 'running') {
    icon = <LoaderCircleIcon aria-hidden="true" className="size-4 text-muted-foreground motion-safe:animate-spin" />
    title = `Checking ${nodes}`
    text = 'Each node is checked at the same time. A node that doesn\'t answer takes up to 15 seconds to give up on.'
  } else if (status === 'failed') {
    icon = <CircleXIcon aria-hidden="true" className="size-4 text-destructive" />
    title = "The checks couldn't run"
    text = run.error ?? 'Something went wrong before any node was checked.'
  } else if (failedNodes.length > 0) {
    icon = <CircleXIcon aria-hidden="true" className="size-4 text-destructive" />
    title = `${nameList(failedNodes)} ${failedNodes.length === 1 ? 'needs' : 'need'} fixing`
    text = 'Resolve issues lists what to fix on each node, and runs the fixes Velrod has once you allow them, then checks again.'
  } else if (totals.warnings > 0) {
    icon = <TriangleAlertIcon aria-hidden="true" className="size-4 text-warning" />
    title = 'Ready, with warnings'
    text = 'Nothing blocks setup, but read the warnings in Resolve issues: they say what to look at, or what setup will change.'
  } else {
    icon = <CircleCheckIcon aria-hidden="true" className="size-4 text-success" />
    title = 'All checks passed'
    text = 'Every node is ready for setup.'
  }

  const issues = status === 'done' ? issuesByNode(cluster, run) : []

  // The buttons and any error stay outside the fold, so folding never hides them
  return (
    <div className="relative shrink-0 border-b">
      <Fold
        label="Node checks"
        summary={
          <span className="flex min-w-0 items-start gap-1.5">
            <span className="mt-0.5 shrink-0">{icon}</span>
            {title}
          </span>
        }
        open={open}
        onOpenChange={onOpenChange}
        summaryRef={summaryRef}
        // Room for the buttons pinned beside it, from sm up
        summaryClassName={isFinished(status) ? (issues.length > 0 ? 'sm:pr-64' : 'sm:pr-32') : undefined}
      >
        <div className="flex flex-col gap-0.5 text-sm text-muted-foreground">
          <p>{text}</p>
          {status === 'done' && run.startedAt && run.finishedAt ? (
            <p>
              {run.fixes.length > 0 ? `Ran ${plural(run.fixes.length, 'fix', 'fixes')}, then checked ` : 'Checked '}
              <time dateTime={run.finishedAt}>{finishedFormat.format(new Date(run.finishedAt))}</time>, in{' '}
              {duration(run.startedAt, run.finishedAt)}. Velrod doesn't set clusters up yet; that comes next.
            </p>
          ) : null}
        </div>
      </Fold>
      {isFinished(status) ? (
        // Pinned to the summary line, so the text below it can use the full width; on phones, in a row below it
        <div className="flex gap-2 px-4 pb-3 sm:absolute sm:top-1 sm:right-4 sm:p-0">
          {issues.length > 0 ? <ResolveIssues clusterId={cluster.id} run={run} nodes={issues} onStarted={onStarted} /> : null}
          <Button type="button" size="sm" variant="outline" onClick={checkNodes} disabled={pending}>
            {pending ? 'Starting…' : 'Check again'}
          </Button>
        </div>
      ) : null}
      {error ? (
        <div className="px-4 pb-3">
          <FormErrors title="Couldn't start the checks." errors={[error]} />
        </div>
      ) : null}
    </div>
  )
}

// Says what happened at each turn of the run, without reading out every line of the log
function Announcement({
  cluster,
  run,
  status,
  totals,
}: {
  cluster: Cluster
  run: PrecheckRun
  status: PrecheckRunStatus
  totals: Tally
}) {
  const ref = useRef<HTMLParagraphElement>(null)
  let message: string
  if (status === 'queued') message = "Waiting for Velrod's worker to start the checks."
  else if (status === 'running' && run.fixes.length > 0)
    message = `Running ${plural(run.fixes.length, 'fix', 'fixes')}, then checking ${plural(cluster.nodes.length, 'node', 'nodes')}.`
  else if (status === 'running') message = `Checking ${plural(cluster.nodes.length, 'node', 'nodes')}.`
  else if (status === 'failed') message = `The checks couldn't run. ${run.error ?? ''}`
  else message = `Checks finished: ${totals.passed} passed, ${plural(totals.warnings, 'warning', 'warnings')} and ${totals.failed} failed.`

  // A live region that appears with text already in it isn't announced reliably, so it fills in after mounting
  useEffect(() => {
    if (ref.current) ref.current.textContent = message
  }, [message])
  return <p ref={ref} role="status" className="sr-only" />
}

// The run's log as a table, which can be filtered, then copied or downloaded as shown
function LogPanel({
  cluster,
  run,
  lines,
  connection,
  status,
}: {
  cluster: Cluster
  run: PrecheckRun
  lines: PrecheckLogLine[]
  connection: LogConnection
  status: PrecheckRunStatus
}) {
  const [query, setQuery] = useState('')
  const [wrap, setWrap] = useState(true)
  const names = new Map(cluster.nodes.map((n) => [n.id, n.name]))
  const rows: LogRow[] = lines.map((l) => ({
    id: l.id,
    time: l.time,
    level: l.level,
    source: l.nodeId ? (names.get(l.nodeId) ?? 'node') : undefined,
    message: l.message,
  }))
  const shown = rows.filter((r) => matchesFilter(r, query))
  // Times count from the start of the run, as in a build log
  const start = run.startedAt ?? lines[0]?.time ?? run.createdAt
  const last = lines.at(-1)
  const longest = last ? formatOffset(last.time, start) : '00:00'

  let empty: ReactNode
  if (rows.length > 0) empty = <EmptyLog title="No matching lines" text="Clear the filter to see every line." />
  else if (status === 'queued') empty = <EmptyLog title="Waiting for output" text="The log appears here as the checks run." />
  else empty = <EmptyLog title="No lines yet" text="Velrod is connecting to the log." />

  return (
    // Short screens scroll the page rather than squeeze the log below a usable height
    <section aria-labelledby="log-heading" className="flex min-h-72 flex-1 flex-col">
      <h3 id="log-heading" className="sr-only">
        Log
      </h3>
      <div className="flex shrink-0 items-center gap-2 border-b px-4 py-2">
        <div className="relative min-w-0 flex-1">
          <SearchIcon
            aria-hidden="true"
            className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-muted-foreground"
          />
          <Input
            type="search"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            aria-label="Filter the log"
            placeholder="Filter by a node or any text"
            autoComplete="off"
            spellCheck={false}
            className="pl-9"
          />
        </div>
        <CopyButton text={() => logsAsText(shown)} label="Copy the log" disabled={shown.length === 0} />
        <Button
          type="button"
          size="icon"
          variant="outline"
          aria-label="Download the log"
          title="Download the log"
          disabled={shown.length === 0}
          onClick={() => downloadText(`${cluster.name}-node-checks-${run.id.slice(0, 8)}.log`, `${logsAsText(shown)}\n`)}
        >
          <DownloadIcon aria-hidden="true" />
        </Button>
      </div>
      <ConnectionNote connection={connection} />
      <LogTable
        rows={shown}
        label="Node checks log"
        formatTime={(time) => formatOffset(time, start)}
        timeChars={longest.length}
        sourceChars={Math.max(0, ...rows.map((r) => r.source?.length ?? 0))}
        highlight={query}
        wrap={wrap}
        onWrapChange={setWrap}
        empty={empty}
      />
    </section>
  )
}

function EmptyLog({ title, text }: { title: string; text: string }) {
  return (
    <div className="flex h-full flex-col items-center justify-center gap-1 p-6 text-center">
      <p className="text-sm font-medium">{title}</p>
      <p className="text-sm text-muted-foreground">{text}</p>
    </div>
  )
}

function ConnectionNote({ connection }: { connection: LogConnection }) {
  if (connection === 'reconnecting') {
    return (
      <p className="border-b px-4 py-2 text-sm text-muted-foreground">Lost the connection to Velrod. Reconnecting…</p>
    )
  }
  if (connection === 'failed') {
    return (
      <p className="border-b px-4 py-2 text-sm text-destructive">Couldn't follow the log. Reload the page to try again.</p>
    )
  }
  return null
}
