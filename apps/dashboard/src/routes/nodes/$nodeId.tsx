import { useQueryClient, useSuspenseQuery } from '@tanstack/react-query'
import { Link, createFileRoute, notFound, useNavigate } from '@tanstack/react-router'
import { CircleCheckIcon, CircleDashedIcon, CircleXIcon, ClockIcon, LoaderCircleIcon, TriangleAlertIcon } from 'lucide-react'
import { useEffect, useEffectEvent, useRef, useState, type ReactNode } from 'react'
import {
  getGetClusterSuspenseQueryOptions,
  getGetNodeQueryKey,
  getGetNodeSuspenseQueryOptions,
  getNode,
  getStreamPrecheckLogsUrl,
  getStreamRollbackLogsUrl,
  getStreamSetupLogsUrl,
  useStartNodePrecheck,
  type Cluster,
  type Node,
  type PrecheckRun,
  type Rollback,
  type SetupRun,
} from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'
import { Announcement } from '@/components/announcement'
import { Fold } from '@/components/fold'
import { FormErrors } from '@/components/form-field'
import { LoadError } from '@/components/load-error'
import { LogPanel } from '@/components/log-panel'
import { NodeSetupStatus } from '@/components/node-setup'
import { NodeStatusLabel } from '@/components/node-status'
import { PageBody } from '@/components/page-body'
import { RemoveNode } from '@/components/remove-node'
import { ResolveIssues } from '@/components/resolve-issues'
import { RollBackChecks } from '@/components/rollback-checks'
import { Button } from '@/components/ui/button'
import { displayStatus, useRunLog, type RunStatus } from '@/hooks/use-run-log'
import { useSearchWriter } from '@/hooks/use-search-writer'
import { plural } from '@/lib/clusters'
import { duration, finishedFormat } from '@/lib/format'
import { validateLogSearch, type LogView } from '@/lib/logs'
import { busyStatuses, roleLabels } from '@/lib/nodes'
import { isFinished, issuesByNode, latestNodePrecheckQuery, tally } from '@/lib/prechecks'
import { latestNodeRollbackQuery } from '@/lib/rollbacks'
import { latestNodeSetupQuery, latestSetupQuery } from '@/lib/setups'

export const Route = createFileRoute('/nodes/$nodeId')({
  staticData: { fill: true },
  validateSearch: validateLogSearch,
  loader: async ({ context: { queryClient }, params: { nodeId } }) => {
    const res = await queryClient.query(getGetNodeSuspenseQueryOptions(nodeId)).catch((err: unknown) => {
      if (err instanceof ApiError && err.status === 404) throw notFound()
      throw err
    })
    const node = successData(res)
    // The cluster's latest setup says whether the node is one it set up, or one that joins on its own
    await Promise.all([
      queryClient.query(getGetClusterSuspenseQueryOptions(node.clusterId)),
      queryClient.query(latestSetupQuery(node.clusterId)),
      queryClient.query(latestNodePrecheckQuery(nodeId)),
      queryClient.query(latestNodeSetupQuery(nodeId)),
      queryClient.query(latestNodeRollbackQuery(nodeId)),
    ])
    // The page's h1, which the root layout reads
    return { title: node.name }
  },
  head: ({ loaderData }) => ({ meta: [{ title: `${loaderData?.title ?? 'Node'} | Velrod` }] }),
  // The page fills the panel, so its error screen brings the padding other pages get from the layout
  errorComponent: ({ error }) => (
    <PageBody>
      <LoadError title="Couldn't load the node." error={error} />
    </PageBody>
  ),
  component: NodePage,
})

const linkClass = 'rounded-sm underline underline-offset-4 outline-hidden focus-visible:ring-3 focus-visible:ring-ring/50'

function NodePage() {
  const { nodeId } = Route.useParams()
  const { data: node } = useSuspenseQuery({ ...getGetNodeSuspenseQueryOptions(nodeId), select: successData })
  const { data: cluster } = useSuspenseQuery({ ...getGetClusterSuspenseQueryOptions(node.clusterId), select: successData })
  const { data: clusterSetup } = useSuspenseQuery(latestSetupQuery(node.clusterId))
  const { data: run } = useSuspenseQuery(latestNodePrecheckQuery(nodeId))
  const { data: setup } = useSuspenseQuery(latestNodeSetupQuery(nodeId))
  const { data: rollback } = useSuspenseQuery(latestNodeRollbackQuery(nodeId))
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  // A worker added once its cluster is set up joins on its own; the rest are checked and set up with their cluster, as
  // is one that joined before the cluster's setup was rolled back, whose own checks stay
  const joins = cluster.setUp && !clusterSetup?.nodes.some((n) => n.nodeId === node.id)
  // A removal shows from when it waits until the node is gone, or until it fails and the node is removed again
  const removal = rollback?.thenDelete && rollback.status !== 'done' ? rollback : null
  // Its summary takes focus once a removal starts from the dialog, whose button then goes away
  const [removeStarted, setRemoveStarted] = useState(false)
  // The control plane goes only with its cluster, and a node only once nothing runs on it or the cluster
  const canRemove =
    node.role === 'worker' &&
    !node.removing &&
    !busyStatuses.has(node.status) &&
    !cluster.deleting &&
    (!removal || removal.status === 'failed')

  // The log takes whatever height the settings and the row above it leave
  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <Settings
        node={node}
        cluster={cluster}
        remove={
          canRemove ? (
            <RemoveNode
              label="Remove node"
              node={node}
              onRemoved={() => void navigate({ to: '/nodes', search: { removed: node.name } })}
              onRemoving={(started) => {
                queryClient.setQueryData(latestNodeRollbackQuery(node.id).queryKey, started)
                void queryClient.invalidateQueries({ queryKey: getGetNodeQueryKey(node.id) })
                setRemoveStarted(true)
              }}
            />
          ) : undefined
        }
      />
      {removal ? (
        <Removal key={removal.id} node={node} cluster={cluster} rollback={removal} focus={removeStarted} />
      ) : joins ? (
        <OwnChecks key={node.id} node={node} cluster={cluster} run={run} setup={setup} rollback={rollback} />
      ) : (
        <div className="border-b px-4 py-3">
          <h2 className="text-sm font-medium">Checks and setup</h2>
          <p className="text-sm text-muted-foreground">
            {cluster.setUp ? `${node.name} was set up with the rest of ` : `${node.name} is checked and set up with the rest of `}
            <ClusterLink cluster={cluster} />, whose page has the checks, the setup and their logs.
          </p>
        </div>
      )}
    </div>
  )
}

// Every link to the cluster reads the same, its name
function ClusterLink({ cluster }: { cluster: Cluster }) {
  return (
    <Link to="/clusters/$clusterId" params={{ clusterId: cluster.id }} className={linkClass}>
      {cluster.name}
    </Link>
  )
}

const addedFormat = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' })

const Mono = ({ children }: { children: ReactNode }) => (
  <span className="font-mono text-[0.8125rem] wrap-anywhere">{children}</span>
)

// The node's settings, with the button that removes it beside them
function Settings({ node, cluster, remove }: { node: Node; cluster: Cluster; remove: ReactNode }) {
  const rows: { term: string; value: ReactNode }[] = [
    { term: 'Cluster', value: <ClusterLink cluster={cluster} /> },
    { term: 'Role', value: roleLabels[node.role] },
    { term: 'Status', value: <NodeStatusLabel status={node.status} removing={node.removing} /> },
    { term: 'Address', value: <Mono>{node.address}</Mono> },
    { term: 'SSH user', value: <Mono>{node.sshUser}</Mono> },
    { term: 'SSH port', value: <span className="tabular-nums">{node.sshPort}</span> },
    { term: 'Internal IP', value: node.internalIp ? <Mono>{node.internalIp}</Mono> : 'The address of its default route' },
    { term: 'Added', value: <time dateTime={node.createdAt}>{addedFormat.format(new Date(node.createdAt))}</time> },
  ]
  // Closed to one line, so the log keeps the room
  return (
    <div className="relative shrink-0 border-b">
      <Fold
        label="Settings"
        summary={
          <span className="min-w-0 truncate text-muted-foreground">
            {roleLabels[node.role]} of {cluster.name} · {node.address}
          </span>
        }
        // Room for the button pinned beside it, from sm up
        summaryClassName={remove ? 'sm:pr-36' : undefined}
      >
        <dl className="grid grid-cols-[repeat(auto-fit,minmax(11rem,1fr))] gap-x-6 gap-y-3 pt-1 text-sm">
          {rows.map(({ term, value }) => (
            <div key={term} className="flex min-w-0 flex-col gap-0.5">
              <dt className="text-muted-foreground">{term}</dt>
              <dd>{value}</dd>
            </div>
          ))}
        </dl>
      </Fold>
      {remove ? (
        // Pinned to the summary line; on phones, in a row below it
        <div className="flex px-4 pb-3 sm:absolute sm:top-1 sm:right-4 sm:p-0">{remove}</div>
      ) : null}
    </div>
  )
}

// A worker's removal: the rollback of its setup, then of its checks, each with its log, the last of which removes it.
// Once it's gone, the Nodes list says so.
function Removal({ node, cluster, rollback, focus }: { node: Node; cluster: Cluster; rollback: Rollback; focus: boolean }) {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const search = Route.useSearch()
  const [open, setOpen] = useState(true)
  const summaryRef = useRef<HTMLElement>(null)
  useEffect(() => {
    if (focus) summaryRef.current?.focus()
  }, [focus])
  const refresh = () => {
    void queryClient.invalidateQueries({ queryKey: latestNodeRollbackQuery(node.id).queryKey })
    void queryClient.invalidateQueries({ queryKey: latestNodeSetupQuery(node.id).queryKey })
    void queryClient.invalidateQueries({ queryKey: latestNodePrecheckQuery(node.id).queryKey })
    void queryClient.invalidateQueries({ queryKey: latestSetupQuery(cluster.id).queryKey })
    void queryClient.invalidateQueries({ queryKey: getGetNodeQueryKey(node.id) })
  }
  // The last rollback takes the node with it; one before that queues the next
  const leaveIfGone = () =>
    getNode(node.id).then(refresh, (err: unknown) => {
      if (err instanceof ApiError && err.status === 404) void navigate({ to: '/nodes', search: { removed: node.name } })
      else refresh()
    })
  const log = useRunLog(getStreamRollbackLogsUrl(rollback.id), (end) => (end === 'done' ? void leaveIfGone() : refresh()))
  // A quick removal can be over before its log opens, and the log can't open once the rollback is gone with the node
  const lost = log.connection === 'failed'
  const onLost = useEffectEvent(() => void leaveIfGone())
  useEffect(() => {
    if (lost) onLost()
  }, [lost])
  const status = displayStatus(rollback.status, log.status)

  let icon: ReactNode
  let title: string
  let text: string
  if (status === 'queued') {
    icon = <ClockIcon aria-hidden="true" className="size-4 text-muted-foreground" />
    title = 'Waiting for the worker'
    text = "The removal starts once Velrod's worker picks it up. If it doesn't, make sure velrod worker is running."
  } else if (status === 'failed') {
    icon = <CircleXIcon aria-hidden="true" className="size-4 text-destructive" />
    title = `${node.name} isn't removed`
    text = `${rollback.error ?? 'Something went wrong.'} The log says what went wrong. Fix that, then remove it again: it picks up where it stopped.`
  } else if (rollback.step === 'setup') {
    icon = <LoaderCircleIcon aria-hidden="true" className="size-4 text-muted-foreground motion-safe:animate-spin" />
    title = `Taking ${node.name} out of ${cluster.name}`
    text = `Velrod drains it, undoes every change setup made on it, newest first, and deletes its Node from ${cluster.name}. Then it undoes the fixes the checks ran on it, and removes it. The log shows each step.`
  } else {
    icon = <LoaderCircleIcon aria-hidden="true" className="size-4 text-muted-foreground motion-safe:animate-spin" />
    title = `Undoing the fixes on ${node.name}`
    text = `Velrod undoes the fixes the checks ran on it, newest first, and the log shows each one. Once they are, it removes ${node.name}.`
  }

  return (
    <>
      <div className="shrink-0 border-b">
        <h2 className="sr-only">Removal</h2>
        <Fold
          label="Removal"
          summary={
            <span className="flex min-w-0 items-start gap-1.5">
              <span className="mt-0.5 shrink-0">{icon}</span>
              {title}
            </span>
          }
          open={open}
          onOpenChange={setOpen}
          summaryRef={summaryRef}
        >
          <p className="text-sm text-muted-foreground">{text}</p>
        </Fold>
      </div>
      <Announcement message={removalMessage(node, cluster, rollback, status)} />
      <LogPanel
        names={new Map(cluster.nodes.map((n) => [n.id, n.name]))}
        search={search}
        lines={log.lines}
        connection={log.connection}
        status={status}
        start={rollback.startedAt ?? rollback.createdAt}
        label="Removal log"
        what="removal"
        fileName={`${cluster.name}-${node.name}-removal-${rollback.step}-${rollback.id.slice(0, 8)}.log`}
      />
    </>
  )
}

// Starting a check, or noticing one already started, both end on the run the API is working
function useCheckNode(node: Node, onStarted: () => void) {
  const queryClient = useQueryClient()
  const start = useStartNodePrecheck()
  const [error, setError] = useState<string>()
  const { queryKey } = latestNodePrecheckQuery(node.id)

  const checkNode = () => {
    setError(undefined)
    start.mutate(
      { nodeId: node.id },
      {
        onSuccess: (res) => {
          onStarted()
          queryClient.setQueryData(queryKey, successData(res))
          void queryClient.invalidateQueries({ queryKey: getGetNodeQueryKey(node.id) })
        },
        onError: (err) => {
          if (err instanceof ApiError && err.status === 409) {
            void queryClient.invalidateQueries({ queryKey })
            void queryClient.invalidateQueries({ queryKey: latestNodeRollbackQuery(node.id).queryKey })
            void queryClient.invalidateQueries({ queryKey: getGetNodeQueryKey(node.id) })
            // One already running is followed instead; anything else stands in the way, and says what
            if (err.problem?.title === 'Already checking') return onStarted()
          }
          setError(err.message)
        },
      },
    )
  }
  return { checkNode, pending: start.isPending, error }
}

// The node's own runs, as it joins a cluster that's set up: its latest check, its setup and a rollback, each with its
// row, and the log of whichever the person follows
function OwnChecks({
  node,
  cluster,
  run,
  setup,
  rollback: latestRollback,
}: {
  node: Node
  cluster: Cluster
  run: PrecheckRun | null
  setup: SetupRun | null
  rollback: Rollback | null
}) {
  const queryClient = useQueryClient()
  const search = Route.useSearch()
  const write = useSearchWriter()
  // Which run's row takes focus, when the person starts one from a button that then goes away
  const [started, setStarted] = useState<'checks' | 'setup'>()
  // Which step a rollback just removed, to say so
  const [rolledBack, setRolledBack] = useState<Rollback['step']>()
  const refresh = (queryKey: readonly unknown[]) => {
    void queryClient.invalidateQueries({ queryKey })
    void queryClient.invalidateQueries({ queryKey: getGetNodeQueryKey(node.id) })
  }
  // A rollback shows while it waits, runs or has failed, until its step runs again; one that's done removed its step
  const since = latestRollback?.step === 'setup' ? setup?.createdAt : run?.createdAt
  const rollback =
    latestRollback && latestRollback.status !== 'done' && (!since || Date.parse(latestRollback.createdAt) > Date.parse(since))
      ? latestRollback
      : null
  const checksLog = useRunLog(run ? getStreamPrecheckLogsUrl(run.id) : null, () => refresh(latestNodePrecheckQuery(node.id).queryKey))
  const setupLog = useRunLog(setup ? getStreamSetupLogsUrl(setup.id) : null, () => refresh(latestNodeSetupQuery(node.id).queryKey))
  const rollbackLog = useRunLog(rollback ? getStreamRollbackLogsUrl(rollback.id) : null, (end) => {
    if (end === 'done' && rollback) setRolledBack(rollback.step)
    // Done, it removed its step; either way, what's left of the step changed
    void queryClient.invalidateQueries({ queryKey: latestNodeRollbackQuery(node.id).queryKey })
    void queryClient.invalidateQueries({ queryKey: latestNodeSetupQuery(node.id).queryKey })
    refresh(latestNodePrecheckQuery(node.id).queryKey)
  })
  const checksStatus = run ? displayStatus(run.status, checksLog.status) : undefined
  const setupStatus = setup ? displayStatus(setup.status, setupLog.status) : undefined
  const rollbackStatus = rollback ? displayStatus(rollback.status, rollbackLog.status) : undefined
  const settingUp = setupStatus === 'queued' || setupStatus === 'running'
  const rollingBack = rollbackStatus === 'queued' || rollbackStatus === 'running'
  // What the server asks of a setup and its rollback, so their buttons only show when they would start one
  const canSetUp = !!run && checksStatus === 'done' && tally(run.nodes.flatMap((n) => n.results)).failed === 0 && !settingUp && !rollingBack
  const canRollBackSetup = !!setup && isFinished(setupStatus) && (!run || isFinished(checksStatus)) && !rollingBack

  // The latest run's log shows until the person picks another; a pick made before a reload holds for the runs there
  // were then, and lapses once another starts
  const times: [LogView, string | undefined][] = [
    ['checks', run?.createdAt],
    ['setup', setup?.createdAt],
    ['rollback', rollback?.createdAt],
  ]
  const views = times.filter(([, at]) => at).map(([view]) => view)
  const latest = times.reduce((a, b) => (b[1] && (!a[1] || Date.parse(b[1]) > Date.parse(a[1])) ? b : a))[0]
  const runs = `${run?.id ?? ''}/${setup?.id ?? ''}/${rollback?.id ?? ''}`
  const [picked, setPicked] = useState(() => (search.log ? { view: search.log, runs } : undefined))
  const pick = picked?.runs === runs && views.includes(picked.view) ? picked.view : undefined
  const view = pick ?? latest
  // The URL forgets a pick that has lapsed, as the page does
  useEffect(() => {
    if (search.log && !pick) write((prev) => ({ ...prev, log: undefined }))
  }, [search.log, pick, write])
  // Newest first, as the cluster page orders them
  const order: LogView[] = ['rollback', 'setup', 'checks']
  const following =
    view === 'rollback' && rollback && rollbackStatus
      ? {
          log: rollbackLog,
          status: rollbackStatus,
          start: rollback.startedAt ?? rollback.createdAt,
          label: 'Rollback log',
          what: 'rollback',
          fileName: `${cluster.name}-${node.name}-${rollback.step}-rollback-${rollback.id.slice(0, 8)}.log`,
        }
      : view === 'setup' && setup && setupStatus
        ? {
            log: setupLog,
            status: setupStatus,
            start: setup.startedAt ?? setup.createdAt,
            label: 'Setup log',
            what: 'setup',
            fileName: `${cluster.name}-${node.name}-setup-${setup.id.slice(0, 8)}.log`,
          }
        : run && checksStatus
          ? {
              log: checksLog,
              status: checksStatus,
              start: run.startedAt ?? run.createdAt,
              label: 'Node checks log',
              what: 'checks',
              fileName: `${cluster.name}-${node.name}-checks-${run.id.slice(0, 8)}.log`,
            }
          : undefined

  return (
    <>
      {run && checksStatus ? (
        <RunRow
          node={node}
          cluster={cluster}
          run={run}
          status={checksStatus}
          rollback={rollback?.step === 'checks' ? rollback : null}
          rollbackStatus={rollback?.step === 'checks' ? rollbackStatus : undefined}
          locked={
            settingUp
              ? "The node isn't checked or fixed while it's being set up."
              : rollingBack && rollback?.step === 'setup'
                ? "The node isn't checked or fixed while its setup is rolled back."
                : setup
                ? 'The checks ran before setup, which changed the node. Roll the setup back to check or fix it again.'
                : undefined
          }
          focus={started === 'checks'}
          onStarted={() => setStarted('checks')}
        />
      ) : (
        <NotChecked node={node} cluster={cluster} onStarted={() => setStarted('checks')} />
      )}
      {setup || canSetUp ? (
        <NodeSetupStatus
          key={setup?.id ?? 'none'}
          node={node}
          cluster={cluster}
          run={setup}
          status={setupStatus}
          rollback={rollback?.step === 'setup' ? rollback : null}
          rollbackStatus={rollback?.step === 'setup' ? rollbackStatus : undefined}
          canSetUp={canSetUp}
          canRollBack={canRollBackSetup}
          focus={started === 'setup'}
          onStarted={() => setStarted('setup')}
        />
      ) : null}
      {run && checksStatus ? <Announcement message={checksMessage(node, run, checksStatus)} /> : null}
      {setup && setupStatus ? <Announcement message={setupMessage(node, cluster, setup, setupStatus)} /> : null}
      {rollback && rollbackStatus ? <Announcement message={rollbackMessage(node, rollback, rollbackStatus)} /> : null}
      {rolledBack && !rollback ? (
        <Announcement
          message={
            rolledBack === 'checks'
              ? `Rollback finished: ${node.name}'s checks are removed, as if they never ran.`
              : `Rollback finished: ${node.name} is as it was before setup, and no longer in ${cluster.name}.`
          }
        />
      ) : null}
      {following ? (
        <LogPanel
          names={new Map(cluster.nodes.map((n) => [n.id, n.name]))}
          search={search}
          lines={following.log.lines}
          connection={following.log.connection}
          status={following.status}
          start={following.start}
          label={following.label}
          what={following.what}
          fileName={following.fileName}
          view={
            views.length > 1
              ? {
                  current: view,
                  options: order.filter((v) => views.includes(v)),
                  onChange: (v) => {
                    setPicked({ view: v, runs })
                    write((prev) => ({ ...prev, log: v }))
                  },
                }
              : undefined
          }
        />
      ) : null}
    </>
  )
}

function NotChecked({ node, cluster, onStarted }: { node: Node; cluster: Cluster; onStarted: () => void }) {
  const { checkNode, pending, error } = useCheckNode(node, onStarted)
  return (
    <div className="flex flex-col items-start gap-3 border-b px-4 py-3">
      <h2 className="flex items-center gap-1.5 text-sm font-medium">
        <CircleDashedIcon aria-hidden="true" className="size-4 text-muted-foreground" />
        Not checked
      </h2>
      <p className="text-sm text-muted-foreground">
        Velrod logs in to {node.name} over SSH and checks everything joining {cluster.name} needs, then compares it with{' '}
        {cluster.name}'s other nodes, so it isn't a clone of one. The checks only read: they change nothing.
      </p>
      <Button type="button" onClick={checkNode} disabled={pending}>
        {pending ? 'Starting…' : 'Check node'}
      </Button>
      <FormErrors title="Couldn't start the checks." errors={error ? [error] : []} />
    </div>
  )
}

function RunRow({
  node,
  cluster,
  run,
  status,
  rollback,
  rollbackStatus,
  locked,
  focus,
  onStarted,
}: {
  node: Node
  cluster: Cluster
  run: PrecheckRun
  status: RunStatus
  // A rollback of the node's checks waiting, running or failed; one that's done removed the checks with it
  rollback: Rollback | null
  rollbackStatus: RunStatus | undefined
  // Why the node isn't checked or fixed now, while a setup runs or stands
  locked: string | undefined
  focus: boolean
  onStarted: () => void
}) {
  const { checkNode, pending, error } = useCheckNode(node, onStarted)
  const [open, setOpen] = useState(true)
  // Takes focus when a run starts from a button that then goes away
  const summaryRef = useRef<HTMLElement>(null)
  useEffect(() => {
    if (focus) summaryRef.current?.focus()
  }, [focus])

  const totals = tally(run.nodes.flatMap((n) => n.results))
  let icon: ReactNode
  let title: string
  let text: string
  if (rollback && rollbackStatus === 'queued') {
    icon = <ClockIcon aria-hidden="true" className="size-4 text-muted-foreground" />
    title = 'Waiting for the worker'
    text = "The rollback starts once Velrod's worker picks it up. If it doesn't, make sure velrod worker is running."
  } else if (rollback && rollbackStatus === 'running') {
    icon = <LoaderCircleIcon aria-hidden="true" className="size-4 text-muted-foreground motion-safe:animate-spin" />
    title = rollback.undoFixes ? `Undoing the fixes on ${node.name}` : 'Rolling the checks back'
    text = rollback.undoFixes
      ? 'Velrod undoes the fixes it ran, newest first, and the log shows each one. Once they are, the checks are removed, as if they never ran.'
      : 'Velrod removes the checks, as if they never ran, and keeps the fixes it ran.'
  } else if (rollback && rollbackStatus === 'failed') {
    icon = <CircleXIcon aria-hidden="true" className="size-4 text-destructive" />
    title = "The checks aren't rolled back"
    text = `${rollback.error ?? 'Something went wrong.'} The log says which fix couldn't be undone, and why. Fix that, then roll back again: it picks up where it stopped.`
  } else if (status === 'queued') {
    icon = <ClockIcon aria-hidden="true" className="size-4 text-muted-foreground" />
    title = 'Waiting for the worker'
    text = "The checks start once Velrod's worker picks them up. If they don't, make sure velrod worker is running."
  } else if (status === 'running' && run.fixes.length > 0) {
    icon = <LoaderCircleIcon aria-hidden="true" className="size-4 text-muted-foreground motion-safe:animate-spin" />
    title = `Running ${plural(run.fixes.length, 'fix', 'fixes')}, then checking ${node.name}`
    text = 'Velrod runs the fixes you allowed as root, waits for the node to come back if it restarts, then checks it again. A restart takes a minute or so.'
  } else if (status === 'running') {
    icon = <LoaderCircleIcon aria-hidden="true" className="size-4 text-muted-foreground motion-safe:animate-spin" />
    title = `Checking ${node.name}`
    text = `Velrod checks it, and reads ${cluster.name}'s other nodes, changing nothing, to compare it with them. A node that doesn't answer takes up to 15 seconds to give up on.`
  } else if (status === 'failed') {
    icon = <CircleXIcon aria-hidden="true" className="size-4 text-destructive" />
    title = "The checks couldn't run"
    text = run.error ?? 'Something went wrong before the node was checked.'
  } else if (totals.failed > 0) {
    icon = <CircleXIcon aria-hidden="true" className="size-4 text-destructive" />
    title = `${node.name} needs fixing`
    text = 'Resolve issues lists what to fix, and runs the fixes Velrod has once you allow them, then checks again.'
  } else if (totals.warnings > 0) {
    icon = <TriangleAlertIcon aria-hidden="true" className="size-4 text-warning" />
    title = 'Ready, with warnings'
    text = `Nothing keeps ${node.name} from joining ${cluster.name}, but read the warnings in Resolve issues: they say what to look at, or what setup will change.`
  } else {
    icon = <CircleCheckIcon aria-hidden="true" className="size-4 text-success" />
    title = 'All checks passed'
    // Once setup has started, the checks are what it went on
    text = locked ? `They found nothing to keep ${node.name} from joining ${cluster.name}.` : `${node.name} is ready to join ${cluster.name}.`
  }

  const issues = status === 'done' ? issuesByNode(cluster, run) : []
  const rollingBack = rollbackStatus === 'queued' || rollbackStatus === 'running'
  const actions = isFinished(status) && !rollingBack && !locked
  const rollBack = rollbackStatus === 'failed' ? 'Roll back again' : 'Roll back'
  const buttons = actions ? (issues.length > 0 ? 3 : 2) : 0

  // The buttons and any error stay outside the fold, so folding never hides them
  return (
    <div className="relative shrink-0 border-b">
      <h2 className="sr-only">Node checks</h2>
      <Fold
        label="Node checks"
        summary={
          <span className="flex min-w-0 items-start gap-1.5">
            <span className="mt-0.5 shrink-0">{icon}</span>
            {title}
          </span>
        }
        open={open}
        onOpenChange={setOpen}
        summaryRef={summaryRef}
        // Room for the buttons pinned beside it, from sm up
        summaryClassName={(['', 'sm:pr-32', 'sm:pr-64', 'sm:pr-96'] as const)[buttons] || undefined}
      >
        <div className="flex flex-col gap-0.5 text-sm text-muted-foreground">
          <p>{text}</p>
          {status === 'done' && run.startedAt && run.finishedAt ? (
            <p>
              {run.fixes.length > 0 ? `Ran ${plural(run.fixes.length, 'fix', 'fixes')}, then checked ` : 'Checked '}
              <time dateTime={run.finishedAt}>{finishedFormat.format(new Date(run.finishedAt))}</time>, in{' '}
              {duration(run.startedAt, run.finishedAt)}.
            </p>
          ) : null}
          {locked ? <p>{locked}</p> : null}
        </div>
      </Fold>
      {actions ? (
        // Pinned to the summary line, so the text below it can use the full width; on phones, in a row below it
        <div className="flex gap-2 px-4 pb-3 sm:absolute sm:top-1 sm:right-4 sm:p-0">
          <RollBackChecks cluster={cluster} node={node} label={rollBack} onStarted={onStarted} />
          {issues.length > 0 ? (
            <ResolveIssues latestKey={latestNodePrecheckQuery(node.id).queryKey} run={run} nodes={issues} onStarted={onStarted} />
          ) : null}
          <Button type="button" size="sm" variant="outline" onClick={checkNode} disabled={pending}>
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

function checksMessage(node: Node, run: PrecheckRun, status: RunStatus) {
  if (status === 'queued') return "Waiting for Velrod's worker to start the checks."
  if (status === 'running' && run.fixes.length > 0) return `Running ${plural(run.fixes.length, 'fix', 'fixes')}, then checking ${node.name}.`
  if (status === 'running') return `Checking ${node.name}.`
  if (status === 'failed') return `The checks couldn't run. ${run.error ?? ''}`
  const totals = tally(run.nodes.flatMap((n) => n.results))
  return `Checks finished: ${totals.passed} passed, ${plural(totals.warnings, 'warning', 'warnings')} and ${totals.failed} failed.`
}

function setupMessage(node: Node, cluster: Cluster, setup: SetupRun, status: RunStatus) {
  if (status === 'queued') return "Waiting for Velrod's worker to start the setup."
  if (status === 'running') return `Setting up ${node.name}.`
  if (status === 'failed') return `Setup failed. ${setup.error ?? ''}`
  return `Setup finished: ${node.name} has joined ${cluster.name}.`
}

function rollbackMessage(node: Node, rollback: Rollback, status: RunStatus) {
  const what = rollback.step === 'setup' ? 'setup' : 'checks'
  if (status === 'queued') return "Waiting for Velrod's worker to start the rollback."
  if (status === 'running') return `Rolling ${node.name}'s ${what} back.`
  if (status === 'failed') return `Rollback failed. ${rollback.error ?? ''}`
  return rollback.step === 'setup'
    ? `Rollback finished: ${node.name} is as it was before setup.`
    : `Rollback finished: ${node.name}'s checks are removed, as if they never ran.`
}

function removalMessage(node: Node, cluster: Cluster, rollback: Rollback, status: RunStatus) {
  if (status === 'queued') return "Waiting for Velrod's worker to start the removal."
  if (status === 'failed') return `Removal failed. ${rollback.error ?? ''}`
  if (status === 'running') return rollback.step === 'setup' ? `Taking ${node.name} out of ${cluster.name}.` : `Undoing the fixes on ${node.name}.`
  return rollback.step === 'setup' ? `${node.name} is out of ${cluster.name}.` : `Removing ${node.name}.`
}
