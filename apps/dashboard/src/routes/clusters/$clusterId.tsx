import { useQueryClient, useSuspenseQuery } from '@tanstack/react-query'
import { createFileRoute, notFound } from '@tanstack/react-router'
import {
  ArrowDownIcon,
  CheckIcon,
  CircleCheckIcon,
  CircleXIcon,
  ClockIcon,
  LoaderCircleIcon,
  TriangleAlertIcon,
  XIcon,
} from 'lucide-react'
import { useEffect, useId, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import {
  getGetClusterSuspenseQueryOptions,
  useStartPrecheck,
  type Cluster,
  type LogLevel,
  type Node,
  type PrecheckLogLine,
  type PrecheckResult,
  type PrecheckRun,
  type PrecheckRunStatus,
} from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'
import { FormErrors } from '@/components/form-field'
import { LoadError } from '@/components/load-error'
import { Button } from '@/components/ui/button'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { useRunLog, type LogConnection } from '@/hooks/use-run-log'
import { cniLabels, nodeSummary, plural, runtimeLabels } from '@/lib/clusters'
import { isFinished, latestPrecheckQuery, tally, type Tally } from '@/lib/prechecks'
import { cn } from '@/lib/utils'

export const Route = createFileRoute('/clusters/$clusterId')({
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
  errorComponent: ({ error }) => <LoadError title="Couldn't load the cluster." error={error} />,
  component: ClusterPage,
})

const roleLabels: Record<Node['role'], string> = { 'control-plane': 'Control plane', worker: 'Worker' }

function ClusterPage() {
  const { clusterId } = Route.useParams()
  const { data: cluster } = useSuspenseQuery({ ...getGetClusterSuspenseQueryOptions(clusterId), select: successData })
  const { data: run } = useSuspenseQuery(latestPrecheckQuery(clusterId))
  // Set when the person starts a run, so its status takes focus from the button that disappears
  const [focusNewRun, setFocusNewRun] = useState(false)

  return (
    <div className="flex flex-col gap-8">
      <section aria-labelledby="checks-heading" className="flex flex-col gap-4">
        <div className="flex flex-col gap-1">
          <h2 id="checks-heading" className="font-medium">
            Node checks
          </h2>
          <p className="text-sm text-muted-foreground">
            Velrod logs in to each node over SSH and checks everything setup needs. The checks only read: they change
            nothing on the nodes.
          </p>
        </div>
        {run ? (
          <RunView key={run.id} cluster={cluster} run={run} focusStatus={focusNewRun} onStarted={() => setFocusNewRun(true)} />
        ) : (
          <NotChecked cluster={cluster} onStarted={() => setFocusNewRun(true)} />
        )}
      </section>
      <Settings cluster={cluster} />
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
  return (
    <section aria-labelledby="settings-heading" className="flex flex-col gap-3">
      <h2 id="settings-heading" className="font-medium">
        Settings
      </h2>
      <dl className="grid grid-cols-2 gap-x-6 gap-y-3 rounded-lg border p-4 text-sm sm:grid-cols-4">
        {rows.map(({ term, value }) => (
          <div key={term} className="flex min-w-0 flex-col gap-0.5">
            <dt className="text-muted-foreground">{term}</dt>
            <dd>{value}</dd>
          </div>
        ))}
      </dl>
    </section>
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
    <div className="flex flex-col items-start gap-3 rounded-lg border border-dashed p-4">
      <p className="text-sm text-muted-foreground">These nodes haven't been checked yet.</p>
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
}: {
  cluster: Cluster
  run: PrecheckRun
  focusStatus: boolean
  onStarted: () => void
}) {
  const queryClient = useQueryClient()
  const log = useRunLog(run.id, () => {
    void queryClient.invalidateQueries({ queryKey: latestPrecheckQuery(cluster.id).queryKey })
  })
  const status = displayStatus(run.status, log.status)
  const results = new Map(run.nodes.map((n) => [n.nodeId, n.results]))
  const totals = tally(run.nodes.flatMap((n) => n.results))

  return (
    <>
      <RunStatus cluster={cluster} run={run} status={status} totals={totals} focus={focusStatus} onStarted={onStarted} />
      <Announcement cluster={cluster} run={run} status={status} totals={totals} />
      {status !== 'failed' ? (
        <ol role="list" aria-label="Nodes" className="flex flex-col gap-3">
          {cluster.nodes.map((node) => (
            <NodeCard
              key={node.id}
              node={node}
              status={status}
              results={results.get(node.id)}
              lines={log.lines.filter((l) => l.nodeId === node.id)}
            />
          ))}
        </ol>
      ) : null}
      <LogView cluster={cluster} lines={log.lines} connection={log.connection} status={status} />
    </>
  )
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
}: {
  cluster: Cluster
  run: PrecheckRun
  status: PrecheckRunStatus
  totals: Tally
  focus: boolean
  onStarted: () => void
}) {
  const { checkNodes, pending, error } = useCheckNodes(cluster.id, onStarted)
  const headingRef = useRef<HTMLHeadingElement>(null)
  useEffect(() => {
    if (focus) headingRef.current?.focus()
  }, [focus])

  const failedNodes = run.nodes.filter((n) => n.results.some((r) => r.status === 'failed')).length
  const nodes = plural(cluster.nodes.length, 'node', 'nodes')
  let icon: ReactNode
  let title: string
  let text: string
  if (status === 'queued') {
    icon = <ClockIcon aria-hidden="true" className="size-5 text-muted-foreground" />
    title = 'Waiting for the worker'
    text = "The checks start once Velrod's worker picks them up. If they don't, make sure velrod worker is running."
  } else if (status === 'running') {
    icon = <LoaderCircleIcon aria-hidden="true" className="size-5 text-muted-foreground motion-safe:animate-spin" />
    title = `Checking ${nodes}`
    text = 'Each node is checked at the same time. A node that doesn\'t answer takes up to 15 seconds to give up on.'
  } else if (status === 'failed') {
    icon = <CircleXIcon aria-hidden="true" className="size-5 text-destructive" />
    title = "The checks couldn't run"
    text = run.error ?? 'Something went wrong before any node was checked.'
  } else if (failedNodes > 0) {
    icon = <CircleXIcon aria-hidden="true" className="size-5 text-destructive" />
    title = failedNodes === 1 && cluster.nodes.length === 1 ? 'The node needs fixing' : `${plural(failedNodes, 'node needs', 'nodes need')} fixing`
    text = 'Fix what failed, then check again.'
  } else if (totals.warnings > 0) {
    icon = <TriangleAlertIcon aria-hidden="true" className="size-5 text-warning" />
    title = 'Ready, with warnings'
    text = 'Nothing blocks setup, but read the warnings: they say what to look at, or what setup will change.'
  } else {
    icon = <CircleCheckIcon aria-hidden="true" className="size-5 text-success" />
    title = 'All checks passed'
    text = 'Every node is ready for setup.'
  }

  return (
    <div
      className={cn(
        'flex flex-col gap-3 rounded-lg border p-4 sm:flex-row sm:items-start',
        (status === 'failed' || failedNodes > 0) && 'border-destructive/50',
      )}
    >
      <div className="flex flex-1 items-start gap-3">
        <span className="mt-0.5 shrink-0">{icon}</span>
        <div className="flex flex-col gap-1">
          {/* Takes focus when a run starts from the button, which then goes away */}
          <h3 ref={headingRef} tabIndex={-1} className="font-medium outline-hidden">
            {title}
          </h3>
          <p className="text-sm text-muted-foreground">{text}</p>
          {status === 'done' && run.startedAt && run.finishedAt ? (
            <p className="text-sm text-muted-foreground">
              Checked <time dateTime={run.finishedAt}>{finishedFormat.format(new Date(run.finishedAt))}</time>, in{' '}
              {duration(run.startedAt, run.finishedAt)}. Velrod doesn't set clusters up yet; that comes next.
            </p>
          ) : null}
          <FormErrors title="Couldn't start the checks." errors={error ? [error] : []} />
        </div>
      </div>
      {isFinished(status) ? (
        <Button type="button" variant="outline" onClick={checkNodes} disabled={pending} className="self-start">
          {pending ? 'Starting…' : 'Check again'}
        </Button>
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
  else if (status === 'running') message = `Checking ${plural(cluster.nodes.length, 'node', 'nodes')}.`
  else if (status === 'failed') message = `The checks couldn't run. ${run.error ?? ''}`
  else message = `Checks finished: ${totals.passed} passed, ${plural(totals.warnings, 'warning', 'warnings')} and ${totals.failed} failed.`

  // A live region that appears with text already in it isn't announced reliably, so it fills in after mounting
  useEffect(() => {
    if (ref.current) ref.current.textContent = message
  }, [message])
  return <p ref={ref} role="status" className="sr-only" />
}

const statusIcons: Record<PrecheckResult['status'], ReactNode> = {
  passed: <CheckIcon role="img" aria-label="Passed" className="size-4 shrink-0 text-success" />,
  warning: <TriangleAlertIcon role="img" aria-label="Warning" className="size-4 shrink-0 text-warning" />,
  failed: <XIcon role="img" aria-label="Failed" className="size-4 shrink-0 text-destructive" />,
}

function TallyText({ totals }: { totals: Tally }) {
  const parts = [
    totals.failed > 0 ? <span className="text-destructive">{totals.failed} failed</span> : null,
    totals.warnings > 0 ? <span className="text-warning">{plural(totals.warnings, 'warning', 'warnings')}</span> : null,
    totals.passed > 0 ? <span>{totals.passed} passed</span> : null,
  ].filter(Boolean)
  return (
    <span className="text-sm text-muted-foreground">
      {parts.map((part, i) => (
        <span key={i}>
          {i > 0 ? ', ' : null}
          {part}
        </span>
      ))}
    </span>
  )
}

function NodeCard({
  node,
  status,
  results,
  lines,
}: {
  node: Node
  status: PrecheckRunStatus
  results: PrecheckResult[] | undefined
  lines: PrecheckLogLine[]
}) {
  const headingId = useId()
  // While the run goes on, the log tells how far each node got, and what it's doing
  const live = lines.filter((l) => l.level !== 'info')
  const activity = lines.at(-1)?.level === 'info' ? lines.at(-1)?.message : undefined
  const problems = results?.filter((r) => r.status !== 'passed') ?? []
  const passed = results?.filter((r) => r.status === 'passed') ?? []

  let progress: ReactNode
  if (status === 'done') {
    progress = results ? <TallyText totals={tally(results)} /> : <span className="text-sm text-muted-foreground">Added after this run</span>
  } else if (live.length > 0) {
    progress = <TallyText totals={tally(live.map((l) => ({ status: levelStatus[l.level] })))} />
  } else {
    progress = <span className="text-sm text-muted-foreground">{status === 'queued' ? 'Waiting' : 'Connecting'}</span>
  }

  return (
    <li>
      <section aria-labelledby={headingId} className="flex flex-col gap-3 rounded-lg border p-4">
        <div className="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1">
          <div className="flex flex-wrap items-baseline gap-x-2">
            <h3 id={headingId} className="font-medium">
              {node.name}
            </h3>
            <span className="text-sm text-muted-foreground">
              {roleLabels[node.role]}, <Mono>{`${node.sshUser}@${node.address}:${node.sshPort}`}</Mono>
            </span>
          </div>
          {progress}
        </div>
        {status !== 'done' && activity ? <p className="text-sm text-muted-foreground">{activity}</p> : null}
        {problems.length > 0 ? (
          <ul role="list" className="flex flex-col gap-2">
            {problems.map((r) => (
              <ResultItem key={r.check} result={r} />
            ))}
          </ul>
        ) : null}
        {passed.length > 0 ? (
          <details className="text-sm">
            <summary className="w-fit cursor-pointer rounded-sm text-muted-foreground outline-ring/50 hover:text-foreground focus-visible:outline-3">
              {problems.length === 0 ? `All ${passed.length} checks passed` : `${passed.length} passed checks`}
            </summary>
            <ul role="list" className="mt-2 flex flex-col gap-2">
              {passed.map((r) => (
                <ResultItem key={r.check} result={r} />
              ))}
            </ul>
          </details>
        ) : null}
      </section>
    </li>
  )
}

function ResultItem({ result }: { result: PrecheckResult }) {
  return (
    <li className="flex items-start gap-2 text-sm">
      <span className="mt-0.5">{statusIcons[result.status]}</span>
      <span>
        <span className="font-medium">{result.title}</span>
        <span className="text-muted-foreground">: {result.message}</span>
      </span>
    </li>
  )
}

const levelStatus: Record<LogLevel, PrecheckResult['status']> = {
  info: 'passed',
  success: 'passed',
  warning: 'warning',
  error: 'failed',
}

const levelIcons: Record<LogLevel, ReactNode> = {
  info: <span aria-hidden="true" className="size-4 shrink-0" />,
  success: <CheckIcon role="img" aria-label="OK" className="size-4 shrink-0 text-success" />,
  warning: <TriangleAlertIcon role="img" aria-label="Warning" className="size-4 shrink-0 text-warning" />,
  error: <XIcon role="img" aria-label="Error" className="size-4 shrink-0 text-destructive" />,
}

const timeFormat = new Intl.DateTimeFormat(undefined, { hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23' })

function LogView({
  cluster,
  lines,
  connection,
  status,
}: {
  cluster: Cluster
  lines: PrecheckLogLine[]
  connection: LogConnection
  status: PrecheckRunStatus
}) {
  const [nodeId, setNodeId] = useState('')
  const scrollerRef = useRef<HTMLDivElement>(null)
  const endRef = useRef<HTMLDivElement>(null)
  // Whether the end of the log is in view: new lines keep it there, unless the person scrolled up to read
  const [atEnd, setAtEnd] = useState(true)
  const atEndRef = useRef(true)
  const names = new Map(cluster.nodes.map((n) => [n.id, n.name]))
  const shown = nodeId ? lines.filter((l) => l.nodeId === nodeId) : lines

  useEffect(() => {
    const scroller = scrollerRef.current
    const end = endRef.current
    if (!scroller || !end) return
    const observer = new IntersectionObserver(
      ([entry]) => {
        atEndRef.current = entry.isIntersecting
        setAtEnd(entry.isIntersecting)
      },
      { root: scroller },
    )
    observer.observe(end)
    return () => observer.disconnect()
  }, [])

  // New lines, or another node's, scroll into view if the end was in view
  useLayoutEffect(() => {
    if (atEndRef.current) scrollToEnd(scrollerRef.current)
  }, [shown.length, nodeId])

  let empty = 'Waiting for the worker to start the checks.'
  if (status !== 'queued') empty = nodeId ? 'Nothing logged for this node yet.' : 'Connecting to the log.'

  return (
    <section aria-labelledby="log-heading" className="flex flex-col gap-3">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div className="flex flex-col gap-1">
          <h3 id="log-heading" className="font-medium">
            Log
          </h3>
          <ConnectionNote connection={connection} />
        </div>
        <label className="flex items-center gap-2 text-sm">
          <span className="text-muted-foreground">Show</span>
          <NativeSelect
            value={nodeId}
            onChange={(e) => setNodeId(e.target.value)}
            className="[&>select]:h-8 pointer-coarse:[&>select]:h-11"
          >
            <NativeSelectOption value="">All nodes</NativeSelectOption>
            {cluster.nodes.map((n) => (
              <NativeSelectOption key={n.id} value={n.id}>
                {n.name}
              </NativeSelectOption>
            ))}
          </NativeSelect>
        </label>
      </div>
      <div className="relative">
        {/* Not a live region: lines arrive faster than anyone can listen; the status announces each turn instead */}
        <div
          ref={scrollerRef}
          role="log"
          aria-live="off"
          aria-labelledby="log-heading"
          tabIndex={0}
          className="max-h-[28rem] overflow-y-auto overscroll-contain rounded-lg border bg-muted/40 py-2 font-mono text-[0.8125rem] leading-5 outline-hidden focus-visible:ring-3 focus-visible:ring-ring/50"
        >
          {shown.length === 0 ? (
            <p className="px-3 text-muted-foreground">{empty}</p>
          ) : (
            <ol role="list">
              {shown.map((line) => (
                // On phones the time and icon get a row of their own, leaving the message the full width
                <li key={line.id} className="grid grid-cols-[auto_1fr] gap-x-2 px-3 py-0.5 sm:grid-cols-[auto_auto_1fr] sm:gap-x-3">
                  <span className="mt-0.5 flex sm:order-2">{levelIcons[line.level]}</span>
                  <time dateTime={line.time} className="text-muted-foreground tabular-nums sm:order-1">
                    {timeFormat.format(new Date(line.time))}
                  </time>
                  <span className="col-span-2 min-w-0 wrap-anywhere max-sm:mb-1 sm:order-3 sm:col-span-1">
                    {line.nodeId && !nodeId ? (
                      <span className="text-muted-foreground">{names.get(line.nodeId) ?? 'node'} </span>
                    ) : null}
                    {line.message}
                  </span>
                </li>
              ))}
            </ol>
          )}
          <div ref={endRef} className="h-px" />
        </div>
        {!atEnd ? (
          <Button
            type="button"
            size="sm"
            variant="outline"
            onClick={() => {
              scrollToEnd(scrollerRef.current)
              // The button goes away once the end is in view, so focus moves to the log instead of the page
              scrollerRef.current?.focus()
            }}
            className="absolute right-3 bottom-3 bg-background shadow-sm"
          >
            <ArrowDownIcon aria-hidden="true" />
            Jump to latest
          </Button>
        ) : null}
      </div>
    </section>
  )
}

// Scrolls the log, not the page, so a log out of view stays out of view
function scrollToEnd(scroller: HTMLElement | null) {
  if (scroller) scroller.scrollTop = scroller.scrollHeight
}

function ConnectionNote({ connection }: { connection: LogConnection }) {
  if (connection === 'reconnecting') {
    return <p className="text-sm text-muted-foreground">Lost the connection to Velrod. Reconnecting…</p>
  }
  if (connection === 'failed') {
    return <p className="text-sm text-destructive">Couldn't follow the log. Reload the page to try again.</p>
  }
  return null
}
