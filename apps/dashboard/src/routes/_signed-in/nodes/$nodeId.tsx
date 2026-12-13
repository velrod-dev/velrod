import { useQueryClient, useSuspenseQuery } from '@tanstack/react-query'
import { Link, createFileRoute, notFound, useNavigate } from '@tanstack/react-router'
import { CircleXIcon, ClockIcon, LoaderCircleIcon } from 'lucide-react'
import { useEffect, useEffectEvent, useRef, useState, type ReactNode } from 'react'
import {
  getGetClusterSuspenseQueryOptions,
  getGetNodeQueryKey,
  getGetNodeSuspenseQueryOptions,
  getNode,
  getStreamRollbackLogsUrl,
  type Cluster,
  type Node,
  type PrecheckRun,
  type Rollback,
  type SetupRun,
} from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'
import { Announcement } from '@/components/announcement'
import { LoadError } from '@/components/load-error'
import { LogPanel } from '@/components/log-panel'
import { NodeChecksStatus, NotChecked } from '@/components/node-checks'
import { NodeSetupStatus } from '@/components/node-setup'
import { NodeStatusLabel } from '@/components/node-status'
import { PageBody } from '@/components/page-body'
import { RemoveNode } from '@/components/remove-node'
import { RequestedBy } from '@/components/requested-by'
import { StatusRow } from '@/components/status-row'
import { useAllowed } from '@/hooks/use-allowed'
import { displayStatus, useRunLog, type RunStatus } from '@/hooks/use-run-log'
import { useRunViews } from '@/hooks/use-run-views'
import { plural } from '@/lib/clusters'
import { validateLogSearch, type LogView } from '@/lib/logs'
import { busyStatuses, roleLabels } from '@/lib/nodes'
import { isFinished, latestNodePrecheckQuery, tally } from '@/lib/prechecks'
import { latestNodeRollbackQuery } from '@/lib/rollbacks'
import { latestNodeSetupQuery, latestSetupQuery } from '@/lib/setups'

export const Route = createFileRoute('/_signed-in/nodes/$nodeId')({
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

const linkClass = 'rounded-sm underline underline-offset-4 outline-hidden focus-visible:ring-3 focus-visible:ring-ring'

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
  const joins = !node.connected && cluster.setUp && !clusterSetup?.nodes.some((n) => n.nodeId === node.id)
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
          {node.connected ? (
            <p className="text-sm text-muted-foreground">
              {node.name} came with <ClusterLink cluster={cluster} />, which someone else set up and Velrod connected, so
              Velrod doesn't check or set it up, and changes nothing on it
              {node.role === 'worker' ? ' unless you take it out of the cluster.' : '.'}
            </p>
          ) : (
            <p className="text-sm text-muted-foreground">
              {cluster.setUp ? `${node.name} was set up with the rest of ` : `${node.name} is checked and set up with the rest of `}
              <ClusterLink cluster={cluster} />, whose page has the checks, the setup and their logs.
            </p>
          )}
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
  const operate = useAllowed('operate')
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
    <StatusRow
      label="Settings"
      title={
        <span className="min-w-0 truncate text-muted-foreground">
          {roleLabels[node.role]} of {cluster.name} · {node.address}
        </span>
      }
      actions={operate ? remove : undefined}
    >
      <dl className="grid grid-cols-[repeat(auto-fit,minmax(11rem,1fr))] gap-x-6 gap-y-3 pt-1 text-sm">
        {rows.map(({ term, value }) => (
          <div key={term} className="flex min-w-0 flex-col gap-0.5">
            <dt className="text-muted-foreground">{term}</dt>
            <dd>{value}</dd>
          </div>
        ))}
      </dl>
    </StatusRow>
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
    text = node.connected
      ? `Velrod drains it, resets it with kubeadm reset and deletes its Node from ${cluster.name}, keeping its packages, runtime and settings. Then it removes it. The log shows each step.`
      : `Velrod drains it, undoes every change setup made on it, newest first, and deletes its Node from ${cluster.name}. Then it undoes the fixes the checks ran on it, and removes it. The log shows each step.`
  } else {
    icon = <LoaderCircleIcon aria-hidden="true" className="size-4 text-muted-foreground motion-safe:animate-spin" />
    title = `Undoing the fixes on ${node.name}`
    text = `Velrod undoes the fixes the checks ran on it, newest first, and the log shows each one. Once they are, it removes ${node.name}.`
  }

  return (
    <>
      <StatusRow label="Removal" icon={icon} title={title} open={open} onOpenChange={setOpen} summaryRef={summaryRef}>
        <div className="flex flex-col gap-0.5 text-sm text-muted-foreground">
          <p>{text}</p>
          {/* The removal is the rollback, so it's this row's run */}
          <RequestedBy run={rollback} />
        </div>
      </StatusRow>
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
  // Which run's row takes focus, when the person starts one from a button that then goes away
  const [started, setStarted] = useState<'checks' | 'setup'>()
  // Which step a rollback just removed, to say so
  const [rolledBack, setRolledBack] = useState<Rollback['step']>()
  const refresh = (...queryKeys: (readonly unknown[])[]) => {
    for (const queryKey of [...queryKeys, getGetNodeQueryKey(node.id)]) void queryClient.invalidateQueries({ queryKey })
  }
  const { rollback, logs, settingUp, rollingBack, following } = useRunViews({
    checks: run,
    setup,
    rollback: latestRollback,
    search,
    onEnd: {
      checks: () => refresh(latestNodePrecheckQuery(node.id).queryKey),
      setup: () => refresh(latestNodeSetupQuery(node.id).queryKey),
      rollback: (end, rollback) => {
        if (end === 'done') setRolledBack(rollback.step)
        // Done, it removed its step; either way, what's left of the step changed
        refresh(latestNodeRollbackQuery(node.id).queryKey, latestNodeSetupQuery(node.id).queryKey, latestNodePrecheckQuery(node.id).queryKey)
      },
    },
  })
  const checksStatus = run ? displayStatus(run.status, logs.checks.status) : undefined
  const setupStatus = setup ? displayStatus(setup.status, logs.setup.status) : undefined
  const rollbackStatus = rollback ? displayStatus(rollback.status, logs.rollback.status) : undefined
  // What the server asks of a setup and its rollback, so their buttons only show when they would start one
  const canSetUp = !!run && checksStatus === 'done' && tally(run.nodes.flatMap((n) => n.results)).failed === 0 && !settingUp && !rollingBack
  const canRollBackSetup = !!setup && isFinished(setupStatus) && (!run || isFinished(checksStatus)) && !rollingBack
  const fileNames: Record<LogView, string> = {
    checks: 'checks',
    setup: 'setup',
    upgrade: 'upgrade',
    rollback: `${rollback?.step ?? 'checks'}-rollback`,
  }

  return (
    <>
      {run && checksStatus ? (
        <NodeChecksStatus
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
          {...following.panel}
          names={new Map(cluster.nodes.map((n) => [n.id, n.name]))}
          fileName={`${cluster.name}-${node.name}-${fileNames[following.view]}-${following.id.slice(0, 8)}.log`}
        />
      ) : null}
    </>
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
