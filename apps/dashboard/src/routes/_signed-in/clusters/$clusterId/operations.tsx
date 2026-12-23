import { useQueryClient, useSuspenseQuery } from '@tanstack/react-query'
import { Link, createFileRoute, useNavigate } from '@tanstack/react-router'
import { CircleCheckIcon, CircleXIcon, ClockIcon, LoaderCircleIcon, TriangleAlertIcon } from 'lucide-react'
import { useEffect, useRef, useState, type ReactNode } from 'react'
import {
  getCluster,
  getGetClusterSuspenseQueryOptions,
  useStartPrecheck,
  type Cluster,
  type Gateway,
  type PrecheckRun,
  type Rollback,
  type SetupRun,
  type UpgradeRun,
} from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'
import { Announcement } from '@/components/announcement'
import { FormErrors } from '@/components/form-field'
import { GatewayStatus } from '@/components/gateway-status'
import { LogPanel } from '@/components/log-panel'
import { NodeLinks } from '@/components/node-links'
import { Operate } from '@/components/operate'
import { RequestedBy } from '@/components/requested-by'
import { ResolveIssues } from '@/components/resolve-issues'
import { RollBackChecks } from '@/components/rollback-checks'
import { SetupStatus } from '@/components/setup-status'
import { StatusRow } from '@/components/status-row'
import { UpgradeStatus } from '@/components/upgrade-status'
import { Button, buttonVariants } from '@/components/ui/button'
import { useAllowed } from '@/hooks/use-allowed'
import { displayStatus, type RunStatus } from '@/hooks/use-run-log'
import { useRunViews } from '@/hooks/use-run-views'
import { clusterSummary, cniLabels, plural, runtimeLabels } from '@/lib/clusters'
import { dayFormat, duration, finishedFormat, nameList } from '@/lib/format'
import { gatewayQuery } from '@/lib/gateway'
import { validateLogSearch } from '@/lib/logs'
import { isFinished, issuesByNode, latestPrecheckQuery, tally, type Tally } from '@/lib/prechecks'
import { clusterScope } from '@/lib/run-scope'
import { latestRollbackQuery } from '@/lib/rollbacks'
import { busyStatuses } from '@/lib/nodes'
import { latestSetupQuery } from '@/lib/setups'
import { latestUpgradeQuery, upgradePlanQuery } from '@/lib/upgrades'
import { noError } from '@/lib/states'

export const Route = createFileRoute('/_signed-in/clusters/$clusterId/operations')({
  staticData: { fill: true },
  validateSearch: validateLogSearch,
  // The cluster page's own loader read the cluster
  loader: ({ context: { queryClient }, params: { clusterId } }) =>
    Promise.all([
      queryClient.query(latestPrecheckQuery(clusterId)),
      queryClient.query(latestSetupQuery(clusterId)),
      queryClient.query(latestRollbackQuery(clusterId)),
      queryClient.query(latestUpgradeQuery(clusterId)),
      queryClient.query(gatewayQuery(clusterId)),
    ]),
  component: ClusterPage,
})

// Which run's status takes focus, when the person starts one and the button they used goes away
type Started = 'checks' | 'setup' | 'upgrade' | 'gateway'

function ClusterPage() {
  const { clusterId } = Route.useParams()
  const { data: cluster } = useSuspenseQuery({ ...getGetClusterSuspenseQueryOptions(clusterId), select: successData })
  const { data: run } = useSuspenseQuery(latestPrecheckQuery(clusterId))
  const { data: setup } = useSuspenseQuery(latestSetupQuery(clusterId))
  const { data: rollback } = useSuspenseQuery(latestRollbackQuery(clusterId))
  const { data: upgrade } = useSuspenseQuery(latestUpgradeQuery(clusterId))
  const { data: gateway } = useSuspenseQuery(gatewayQuery(clusterId))
  const [started, setStarted] = useState<Started>()
  // Which step a rollback just removed, to say so: the checks' takes their row with it
  const [rolledBack, setRolledBack] = useState<Rollback['step']>()

  // The log takes whatever height the settings and the rows above it leave
  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <Settings cluster={cluster} />
      {cluster.connected ? (
        <ConnectedCluster
          key={cluster.id}
          cluster={cluster}
          upgrade={upgrade}
          gateway={gateway}
          rollback={rollback}
          started={started}
          onStarted={setStarted}
          onRolledBack={setRolledBack}
        />
      ) : run ? (
        <Runs
          key={cluster.id}
          cluster={cluster}
          run={run}
          setup={setup}
          upgrade={upgrade}
          gateway={gateway}
          rollback={rollback}
          started={started}
          onStarted={setStarted}
          onRolledBack={setRolledBack}
        />
      ) : (
        <section aria-labelledby="checks-heading">
          <h2 id="checks-heading" className="px-4 pt-3 text-sm font-medium">
            Node checks
          </h2>
          <NotChecked cluster={cluster} onStarted={() => setStarted('checks')} />
        </section>
      )}
      {rolledBack ? (
        <Announcement message={rolledBackMessages[rolledBack]} />
      ) : null}
    </div>
  )
}

function Settings({ cluster }: { cluster: Cluster }) {
  const controlPlanes = cluster.nodes.filter((n) => n.role === 'control-plane')
  const workers = cluster.nodes.filter((n) => n.role === 'worker')
  const rows: { term: string; value: ReactNode }[] = [
    { term: 'Kubernetes', value: cluster.kubernetesVersion },
    { term: 'Container runtime', value: runtimeLabels[cluster.containerRuntime] },
    { term: 'Pod network add-on', value: cniLabels[cluster.cni] },
    { term: controlPlanes.length > 1 ? 'Control planes' : 'Control plane', value: <NodeLinks nodes={controlPlanes} /> },
    { term: 'Workers', value: workers.length > 0 ? <NodeLinks nodes={workers} /> : 'None' },
    { term: 'Pod network', value: <Mono>{cluster.podNetworkCidr}</Mono> },
    { term: 'Service network', value: <Mono>{cluster.serviceCidr}</Mono> },
    { term: 'DNS domain', value: <Mono>{cluster.dnsDomain}</Mono> },
    {
      term: 'Workloads',
      value: cluster.scheduleOnControlPlane ? 'Allowed on the control plane' : 'Kept off the control plane',
    },
    // Velrod gives kubectl access only on a cluster it sets up
    ...(cluster.connected ? [] : [{ term: 'kubectl', value: kubectlUsers(cluster) }]),
  ]
  // Closed to one line, so the log keeps the room
  return (
    <StatusRow label="Settings" title={<span className="min-w-0 truncate text-muted-foreground">{clusterSummary(cluster)}</span>}>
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

// Who can run kubectl on the control plane: root, and its SSH user if the cluster lets it
function kubectlUsers(cluster: Cluster) {
  const user = cluster.nodes.find((n) => n.role === 'control-plane')?.sshUser
  return cluster.kubectlForSshUser && user && user !== 'root' ? `Root and ${user}` : 'Root only'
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
            void queryClient.invalidateQueries({ queryKey: latestSetupQuery(clusterId).queryKey })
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
      <Operate>
        <Button type="button" onClick={checkNodes} disabled={pending}>
          {pending ? 'Starting…' : 'Check nodes'}
        </Button>
      </Operate>
      <FormErrors title="Couldn't start the checks." errors={error ? [error] : []} />
    </div>
  )
}

type Step = Rollback['step']

const rolledBackMessages: Record<Step, string> = {
  checks: 'Rollback finished: the node checks are removed, as if they never ran.',
  setup: 'Rollback finished: every node is as it was before setup, and the setup is removed.',
  upgrade: 'Rollback finished: every node is as it was right before the upgrade, which is removed.',
  gateway: 'Public traffic is off: no visitors reach the cluster on ports 80 and 443.',
}

/**
 * Which rows are open: the latest step's, and those a page says start open, until the person folds or opens them, which
 * lasts until the step changes.
 */
function useRows(step: Step | undefined) {
  const [toggled, setToggled] = useState<{ step: Step | undefined } & Partial<Record<Step, boolean>>>({ step })
  const mine = toggled.step === step ? toggled : undefined
  return (row: Step, startsOpen = step === row) => ({
    open: mine?.[row] ?? startsOpen,
    onOpenChange: (open: boolean) => setToggled((t) => ({ ...(t.step === step ? t : undefined), step, [row]: open })),
  })
}

// Whether nothing of the cluster's waits or runs, its nodes' own runs included, so an upgrade or its rollback can start
const nodesIdle = (cluster: Cluster) => !cluster.nodes.some((n) => busyStatuses.has(n.status) || n.removing)

// What a rollback's end changes: what's left of its step, or, on the way to deleting the cluster, the cluster itself
function useRollbackEnd(cluster: Cluster, onRolledBack: (step: Rollback['step']) => void) {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  // Whichever step it rolled back, the upgrade and the cluster's version may have gone back with it
  const onUpgradeEnd = useUpgradeEnd(cluster)
  const refresh = () => {
    void queryClient.invalidateQueries({ queryKey: latestRollbackQuery(cluster.id).queryKey })
    void queryClient.invalidateQueries({ queryKey: latestSetupQuery(cluster.id).queryKey })
    void queryClient.invalidateQueries({ queryKey: latestPrecheckQuery(cluster.id).queryKey })
    void queryClient.invalidateQueries({ queryKey: gatewayQuery(cluster.id).queryKey })
    onUpgradeEnd()
  }
  return (end: 'done' | 'failed', rollback: Rollback) => {
    // Done, it removed its step; either way, what's left of the step changed
    if (end === 'done') onRolledBack(rollback.step)
    if (end !== 'done' || !rollback.thenDelete) return refresh()
    // The last rollback takes the cluster with it, and one before that queues the next
    getCluster(cluster.id).then(refresh, (err: unknown) => {
      if (err instanceof ApiError && err.status === 404) void navigate({ to: '/clusters', search: { deleted: cluster.name } })
      else refresh()
    })
  }
}

const noop = () => {}

// What a run's end changes of how public traffic comes in: whether it does, and what's free on the nodes for it
function useGatewayEnd(cluster: Cluster) {
  const queryClient = useQueryClient()
  return () => {
    void queryClient.invalidateQueries({ queryKey: gatewayQuery(cluster.id).queryKey })
    void queryClient.invalidateQueries({ queryKey: getGetClusterSuspenseQueryOptions(cluster.id).queryKey })
  }
}

// What an upgrade's end changes: the cluster's version and its nodes' statuses, and what comes next
function useUpgradeEnd(cluster: Cluster) {
  const queryClient = useQueryClient()
  return () => {
    void queryClient.invalidateQueries({ queryKey: latestUpgradeQuery(cluster.id).queryKey })
    void queryClient.invalidateQueries({ queryKey: upgradePlanQuery(cluster.id).queryKey })
    void queryClient.invalidateQueries({ queryKey: getGetClusterSuspenseQueryOptions(cluster.id).queryKey })
  }
}

/**
 * A cluster someone else set up, which Velrod connected. It has no checks or setup of its own. Its runs are its
 * upgrades and their rollbacks, and the one that removes the workers Velrod set up when it's deleted with them rolled
 * back, which shows here with its log while it waits, runs or has failed.
 */
function ConnectedCluster({
  cluster,
  upgrade,
  gateway,
  rollback: latestRollback,
  started,
  onStarted,
  onRolledBack,
}: {
  cluster: Cluster
  upgrade: UpgradeRun | null
  gateway: Gateway
  rollback: Rollback | null
  started: Started | undefined
  onStarted: (started: Started) => void
  onRolledBack: (step: Rollback['step']) => void
}) {
  const search = Route.useSearch()
  const onRollbackEnd = useRollbackEnd(cluster, onRolledBack)
  const onUpgradeEnd = useUpgradeEnd(cluster)
  const onGatewayEnd = useGatewayEnd(cluster)
  const { rollback, logs, upgrading, opening, rollingBack, latest, following } = useRunViews({
    checks: null,
    setup: null,
    upgrade,
    gateway: gateway.run,
    rollback: latestRollback,
    search,
    onEnd: { checks: noop, setup: noop, upgrade: onUpgradeEnd, gateway: onGatewayEnd, rollback: onRollbackEnd },
  })
  const [open, setOpen] = useState(true)
  // Before the first run, both say what they could do
  const step = latest === 'rollback' ? rollback?.step : latest
  const row = useRows(step)
  const status = rollback ? displayStatus(rollback.status, logs.rollback.status) : undefined
  // Removing the workers Velrod set up is a rollback of their setup, on the way to deleting the cluster
  const removing = rollback?.step === 'setup' && status ? removalState(cluster, rollback, status) : null
  const idle = !upgrading && !opening && !rollingBack && nodesIdle(cluster)

  return (
    <>
      {removing ? (
        <StatusRow label="Connected" icon={removing.icon} title={removing.title} open={open} onOpenChange={setOpen}>
          <p className="text-sm text-muted-foreground">{removing.text}</p>
        </StatusRow>
      ) : (
        <ConnectedNotice cluster={cluster} />
      )}
      {removing || cluster.deleting ? null : (
        <>
          <UpgradeStatus
            cluster={cluster}
            run={upgrade}
            logStatus={logs.upgrade.status}
            rollback={rollback}
            rollbackStatus={status}
            idle={idle}
            focus={started === 'upgrade'}
            onStarted={() => onStarted('upgrade')}
            {...row('upgrade', !step || step === 'upgrade')}
          />
          <GatewayStatus
            cluster={cluster}
            gateway={gateway}
            logStatus={logs.gateway.status}
            rollback={rollback}
            rollbackStatus={status}
            idle={idle}
            focus={started === 'gateway'}
            onStarted={() => onStarted('gateway')}
            {...row('gateway', !step || step === 'gateway')}
          />
        </>
      )}
      {rollback && status ? <Announcement message={rollbackMessage(cluster, rollback, status)} /> : null}
      {following ? (
        <LogPanel
          {...following.panel}
          names={new Map(cluster.nodes.map((n) => [n.id, n.name]))}
          fileName={`${cluster.name}-${following.view === 'rollback' ? `${{ upgrade: 'upgrade-rollback', gateway: 'public-traffic-off' }[rollback?.step as string] ?? 'removing-workers'}` : following.view}-${following.id.slice(0, 8)}.log`}
        />
      ) : null}
    </>
  )
}

// Where removing the workers Velrod set up is, on the way to deleting a connected cluster
function removalState(cluster: Cluster, rollback: Rollback, status: RunStatus) {
  if (status === 'queued') {
    return {
      icon: <ClockIcon aria-hidden="true" className="size-4 text-muted-foreground" />,
      title: 'Waiting for the worker',
      text: "Removing the workers starts once Velrod's worker picks it up. If it doesn't, make sure velrod worker is running.",
    }
  }
  if (status === 'failed') {
    return {
      icon: <CircleXIcon aria-hidden="true" className="size-4 text-destructive" />,
      title: "The workers Velrod set up aren't all removed",
      text: `${rollback.error ?? noError} The log says why it stopped. Fix that, then delete ${cluster.name} again from the clusters list, which picks up where it stopped.`,
    }
  }
  if (status === 'done') return null
  return {
    icon: <LoaderCircleIcon aria-hidden="true" className="size-4 text-muted-foreground motion-safe:animate-spin" />,
    title: 'Removing the workers Velrod set up',
    text: `Velrod drains each worker it set up, undoes what setup changed on it and deletes its Node, then deletes ${cluster.name} from its records. The nodes the cluster came with stay as they are, and the cluster keeps running on them.`,
  }
}

function ConnectedNotice({ cluster }: { cluster: Cluster }) {
  return (
    <section aria-labelledby="connected-heading" className="flex flex-col items-start gap-3 border-b px-4 pt-3 pb-4">
      <h2 id="connected-heading" className="text-sm font-medium">
        Connected
      </h2>
      <p className="text-sm text-muted-foreground">
        Someone else set {cluster.name} up, and Velrod connected it on{' '}
        <time dateTime={cluster.createdAt}>{dayFormat.format(new Date(cluster.createdAt))}</time>. Velrod doesn't
        check or set up the nodes it came with, and changes nothing on them. Workers you add are checked and set up,
        then join the cluster.
      </p>
      <Operate>
        {/* The cluster is chosen already, so the form opens on the node's own step */}
        <Link to="/nodes/new" search={{ clusterId: cluster.id, step: 'node' }} className={buttonVariants({ variant: 'outline' })}>
          Add node
        </Link>
      </Operate>
    </section>
  )
}

// The latest check, setup and upgrade, each with its row, and the log of whichever the person follows
function Runs({
  cluster,
  run,
  setup,
  upgrade,
  gateway,
  rollback: latestRollback,
  started,
  onStarted,
  onRolledBack,
}: {
  cluster: Cluster
  run: PrecheckRun
  setup: SetupRun | null
  upgrade: UpgradeRun | null
  gateway: Gateway
  rollback: Rollback | null
  started: Started | undefined
  onStarted: (started: Started) => void
  onRolledBack: (step: Rollback['step']) => void
}) {
  const queryClient = useQueryClient()
  const search = Route.useSearch()
  const onRollbackEnd = useRollbackEnd(cluster, onRolledBack)
  const onUpgradeEnd = useUpgradeEnd(cluster)
  const onGatewayEnd = useGatewayEnd(cluster)
  const { rollback, logs, settingUp, upgrading, opening, rollingBack, latest, following } = useRunViews({
    checks: run,
    setup,
    upgrade,
    gateway: gateway.run,
    rollback: latestRollback,
    search,
    onEnd: {
      checks: () => void queryClient.invalidateQueries({ queryKey: latestPrecheckQuery(cluster.id).queryKey }),
      setup: () => void queryClient.invalidateQueries({ queryKey: latestSetupQuery(cluster.id).queryKey }),
      upgrade: onUpgradeEnd,
      gateway: onGatewayEnd,
      rollback: onRollbackEnd,
    },
  })
  const status = displayStatus(run.status, logs.checks.status)
  const setupStatus = setup ? displayStatus(setup.status, logs.setup.status) : undefined
  const rollbackStatus = rollback ? displayStatus(rollback.status, logs.rollback.status) : undefined
  const totals = tally(run.nodes.flatMap((n) => n.results))
  const checked = new Set(run.nodes.map((n) => n.nodeId))
  // What the server asks of a setup and a rollback, so their buttons only show when they would start one
  const canSetUp =
    status === 'done' && totals.failed === 0 && cluster.nodes.every((n) => checked.has(n.id)) && !settingUp && !rollingBack
  const canRollBackSetup = !!setup && isFinished(setupStatus) && isFinished(status) && !rollingBack && !upgrading && !opening
  // The checks once nothing rests on them: a setup is rolled back first
  const canRollBackChecks = !setup && isFinished(status) && !rollingBack

  // The latest step's row starts open and the other folded, until the step changes; a rollback shows in its step's row
  const step: Step = latest === 'rollback' ? (rollback?.step ?? 'checks') : (latest ?? 'checks')
  const row = useRows(step)
  const idle = !settingUp && !upgrading && !opening && !rollingBack && nodesIdle(cluster)

  return (
    <>
      <RunStatus
        key={run.id}
        cluster={cluster}
        run={run}
        status={status}
        totals={totals}
        locked={
          settingUp
            ? "The nodes aren't checked or fixed while they're being set up."
            : upgrading
              ? "The nodes aren't checked or fixed while the cluster is upgraded."
              : opening
              ? "The nodes aren't checked or fixed while public traffic is brought in."
              : rollingBack
              ? "The nodes aren't checked or fixed while the cluster is rolled back."
              : setup
                ? 'The checks ran before setup, which changed the nodes. Roll the setup back to check or fix them again.'
                : undefined
        }
        rollback={rollback?.step === 'checks' ? rollback : null}
        rollbackStatus={rollback?.step === 'checks' ? rollbackStatus : undefined}
        canRollBack={canRollBackChecks}
        focus={started === 'checks'}
        onStarted={() => onStarted('checks')}
        {...row('checks')}
      />
      {setup || canSetUp ? (
        <SetupStatus
          key={setup?.id ?? 'none'}
          cluster={cluster}
          run={setup}
          status={setupStatus}
          rollback={rollback?.step === 'setup' ? rollback : null}
          rollbackStatus={rollback?.step === 'setup' ? rollbackStatus : undefined}
          canSetUp={canSetUp}
          canRollBack={canRollBackSetup}
          focus={started === 'setup'}
          onStarted={() => onStarted('setup')}
          {...row('setup', step === 'setup' || !setup)}
        />
      ) : null}
      {setup && (cluster.setUp || upgrade || rollback?.step === 'upgrade') ? (
        <UpgradeStatus
          cluster={cluster}
          run={upgrade}
          logStatus={logs.upgrade.status}
          rollback={rollback}
          rollbackStatus={rollbackStatus}
          idle={idle}
          focus={started === 'upgrade'}
          onStarted={() => onStarted('upgrade')}
          {...row('upgrade')}
        />
      ) : null}
      {cluster.setUp || gateway.on ? (
        <GatewayStatus
          cluster={cluster}
          gateway={gateway}
          logStatus={logs.gateway.status}
          rollback={rollback}
          rollbackStatus={rollbackStatus}
          idle={idle}
          focus={started === 'gateway'}
          onStarted={() => onStarted('gateway')}
          {...row('gateway')}
        />
      ) : null}
      <Announcement message={checksMessage(cluster, run, status, totals)} />
      {setup && setupStatus ? <Announcement message={setupMessage(cluster, setup, setupStatus)} /> : null}
      {rollback && rollbackStatus ? <Announcement message={rollbackMessage(cluster, rollback, rollbackStatus)} /> : null}
      {following ? (
        <LogPanel
          {...following.panel}
          names={new Map(cluster.nodes.map((n) => [n.id, n.name]))}
          fileName={`${cluster.name}-${{ setup: 'setup', upgrade: 'upgrade', gateway: 'public-traffic', rollback: `${rollback?.step ?? 'setup'}-rollback`, checks: 'node-checks' }[following.view]}-${following.id.slice(0, 8)}.log`}
        />
      ) : null}
    </>
  )
}

function RunStatus({
  cluster,
  run,
  status,
  totals,
  locked,
  rollback,
  rollbackStatus,
  canRollBack,
  focus,
  onStarted,
  open,
  onOpenChange,
}: {
  cluster: Cluster
  run: PrecheckRun
  status: RunStatus
  totals: Tally
  // Why the nodes aren't checked or fixed now, while a setup or a rollback runs
  locked: string | undefined
  // A rollback of the checks waiting, running or failed; one that's done removed the checks with it
  rollback: Rollback | null
  rollbackStatus: RunStatus | undefined
  // Nothing rests on the checks, nor runs, so they can be rolled back
  canRollBack: boolean
  focus: boolean
  onStarted: () => void
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  const { checkNodes, pending, error } = useCheckNodes(cluster.id, onStarted)
  const operate = useAllowed('operate')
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
  if (rollback && rollbackStatus === 'queued') {
    icon = <ClockIcon aria-hidden="true" className="size-4 text-muted-foreground" />
    title = 'Waiting for the worker'
    text = "The rollback starts once Velrod's worker picks it up. If it doesn't, make sure velrod worker is running."
  } else if (rollback && rollbackStatus === 'running') {
    icon = <LoaderCircleIcon aria-hidden="true" className="size-4 text-muted-foreground motion-safe:animate-spin" />
    title = rollback.undoFixes ? `Undoing the fixes on ${nodes}` : 'Rolling the checks back'
    text = rollback.thenDelete
      ? `Velrod undoes the fixes it ran, newest first, and the log shows each one. Once they are, it deletes ${cluster.name}.`
      : rollback.undoFixes
        ? 'Velrod undoes the fixes it ran, newest first, and the log shows each one. Once they are, the checks are removed, as if they never ran.'
        : 'Velrod removes the checks, as if they never ran, and keeps the fixes it ran.'
  } else if (rollback && rollbackStatus === 'failed') {
    icon = <CircleXIcon aria-hidden="true" className="size-4 text-destructive" />
    title = "The checks aren't rolled back"
    text = `${rollback.error ?? noError} The log says which fix couldn't be undone, and why. Fix that, then ${rollback.thenDelete ? `delete ${cluster.name} again from the clusters list, which` : 'roll back again: it'} picks up where it stopped.`
  } else if (status === 'queued') {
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
    text = run.error ?? 'The checks stopped before checking any node, without an error message.'
  } else if (failedNodes.length > 0) {
    icon = <CircleXIcon aria-hidden="true" className="size-4 text-destructive" />
    title = `${nameList(failedNodes)} ${failedNodes.length === 1 ? 'needs' : 'need'} fixing`
    // A viewer has no Resolve issues, so the log is where they read what failed
    text = operate
      ? 'Resolve issues lists what to fix on each node, and runs the fixes Velrod has once you allow them, then checks again.'
      : 'The log says what failed on each node. An operator or admin can fix it, then check again.'
  } else if (totals.warnings > 0) {
    icon = <TriangleAlertIcon aria-hidden="true" className="size-4 text-warning" />
    title = 'Ready, with warnings'
    text = `Nothing blocks setup, but read the warnings in ${operate ? 'Resolve issues' : 'the log'}: they say what to look at, or what setup will change.`
  } else {
    icon = <CircleCheckIcon aria-hidden="true" className="size-4 text-success" />
    title = 'All checks passed'
    text = 'Every node is ready for setup.'
  }

  const issues = status === 'done' ? issuesByNode(cluster, run) : []
  const scope = clusterScope(cluster)
  const actions = isFinished(status) && !locked
  const rollBack = canRollBack ? (rollbackStatus === 'failed' ? 'Roll back again' : 'Roll back') : null

  return (
    <StatusRow
      label="Node checks"
      icon={icon}
      title={title}
      open={open}
      onOpenChange={onOpenChange}
      summaryRef={summaryRef}
      actions={
        actions ? (
          <>
            {rollBack ? <RollBackChecks cluster={cluster} scope={scope} label={rollBack} onStarted={onStarted} /> : null}
            {issues.length > 0 ? <ResolveIssues scope={scope} run={run} nodes={issues} onStarted={onStarted} /> : null}
            <Operate>
              <Button type="button" size="sm" variant="outline" onClick={checkNodes} disabled={pending}>
                {pending ? 'Starting…' : 'Check again'}
              </Button>
            </Operate>
          </>
        ) : undefined
      }
      error={error ? <FormErrors title="Couldn't start the checks." errors={[error]} /> : undefined}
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
      <RequestedBy run={run} rollback={rollback} />
      {locked ? <p>{locked}</p> : null}
      </div>
    </StatusRow>
  )
}

function checksMessage(cluster: Cluster, run: PrecheckRun, status: RunStatus, totals: Tally) {
  const nodes = plural(cluster.nodes.length, 'node', 'nodes')
  if (status === 'queued') return "Waiting for Velrod's worker to start the checks."
  if (status === 'running' && run.fixes.length > 0) return `Running ${plural(run.fixes.length, 'fix', 'fixes')}, then checking ${nodes}.`
  if (status === 'running') return `Checking ${nodes}.`
  if (status === 'failed') return `The checks couldn't run. ${run.error ?? ''}`
  return `Checks finished: ${totals.passed} passed, ${plural(totals.warnings, 'warning', 'warnings')} and ${totals.failed} failed.`
}

function setupMessage(cluster: Cluster, setup: SetupRun, status: RunStatus) {
  if (status === 'queued') return "Waiting for Velrod's worker to start the setup."
  if (status === 'running') return `Setting up ${plural(cluster.nodes.length, 'node', 'nodes')}.`
  if (status === 'failed') return `Setup failed. ${setup.error ?? ''}`
  return 'Setup finished: every node is ready for kubeadm.'
}

function rollbackMessage(cluster: Cluster, rollback: Rollback, status: RunStatus) {
  if (status === 'queued') return "Waiting for Velrod's worker to start the rollback."
  if (rollback.step === 'upgrade') {
    if (status === 'running') return 'Rolling the upgrade back, from the backup taken right before it.'
    if (status === 'failed') return `Rollback failed. ${rollback.error ?? ''}`
    return rolledBackMessages.upgrade
  }
  if (rollback.step === 'gateway') {
    if (status === 'running') return 'Turning public traffic off.'
    if (status === 'failed') return `Public traffic isn't all turned off. ${rollback.error ?? ''}`
    return rolledBackMessages.gateway
  }
  if (status === 'running' && cluster.connected) return `Removing the workers Velrod set up, to delete ${cluster.name}.`
  if (status === 'running') {
    const then = rollback.thenDelete ? `, to delete ${cluster.name}` : ''
    return rollback.step === 'checks'
      ? `Rolling the node checks back${then}.`
      : `Rolling setup back${then}.`
  }
  if (status === 'failed') return `Rollback failed. ${rollback.error ?? ''}`
  return rollback.step === 'checks'
    ? 'Rollback finished: the node checks are removed, as if they never ran.'
    : 'Rollback finished: every node is as it was before setup, and the setup is removed.'
}
