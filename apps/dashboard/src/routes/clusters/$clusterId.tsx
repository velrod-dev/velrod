import { useQueryClient, useSuspenseQuery } from '@tanstack/react-query'
import { createFileRoute, notFound, useNavigate } from '@tanstack/react-router'
import { CircleCheckIcon, CircleXIcon, ClockIcon, DownloadIcon, LoaderCircleIcon, SearchIcon, TriangleAlertIcon } from 'lucide-react'
import { useEffect, useRef, useState, type ReactNode } from 'react'
import {
  getCluster,
  getGetClusterSuspenseQueryOptions,
  getStreamPrecheckLogsUrl,
  getStreamRollbackLogsUrl,
  getStreamSetupLogsUrl,
  useStartPrecheck,
  type Cluster,
  type LogLine,
  type PrecheckRun,
  type Rollback,
  type SetupRun,
} from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'
import { CopyButton } from '@/components/copy-button'
import { Fold } from '@/components/fold'
import { FormErrors } from '@/components/form-field'
import { LoadError } from '@/components/load-error'
import { LogTable } from '@/components/log-table'
import { PageBody } from '@/components/page-body'
import { ResolveIssues } from '@/components/resolve-issues'
import { RollBackChecks } from '@/components/rollback-checks'
import { SetupStatus } from '@/components/setup-status'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { useRunLog, type LogConnection, type RunStatus } from '@/hooks/use-run-log'
import { useSearchWriter } from '@/hooks/use-search-writer'
import { cniLabels, nodeSummary, plural, runtimeLabels } from '@/lib/clusters'
import { isSearchValue, searchValue, type SearchValue } from '@/lib/form-search'
import { duration, finishedFormat, nameList } from '@/lib/format'
import { downloadText, formatOffset, logsAsText, matchesFilter, type LogRow } from '@/lib/logs'
import { isFinished, issuesByNode, latestPrecheckQuery, tally, type Tally } from '@/lib/prechecks'
import { latestRollbackQuery } from '@/lib/rollbacks'
import { latestSetupQuery } from '@/lib/setups'

const logViews = ['checks', 'setup', 'rollback'] as const
type LogView = (typeof logViews)[number]

export const Route = createFileRoute('/clusters/$clusterId')({
  staticData: { fill: true },
  // The log the person picked, what they filter it by, and whether its lines wrap
  validateSearch: (search: Record<string, unknown>): { log?: LogView; filter?: SearchValue; wrap?: false } => ({
    log: logViews.find((view) => view === search.log),
    filter: isSearchValue(search.filter) ? search.filter : undefined,
    wrap: search.wrap === false ? false : undefined,
  }),
  loader: async ({ context: { queryClient }, params: { clusterId } }) => {
    const [res] = await Promise.all([
      queryClient.query(getGetClusterSuspenseQueryOptions(clusterId)).catch((err: unknown) => {
        if (err instanceof ApiError && err.status === 404) throw notFound()
        throw err
      }),
      queryClient.query(latestPrecheckQuery(clusterId)),
      queryClient.query(latestSetupQuery(clusterId)),
      queryClient.query(latestRollbackQuery(clusterId)),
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

// Which run's status takes focus, when the person starts one and the button they used goes away
type Started = 'checks' | 'setup'

function ClusterPage() {
  const { clusterId } = Route.useParams()
  const { data: cluster } = useSuspenseQuery({ ...getGetClusterSuspenseQueryOptions(clusterId), select: successData })
  const { data: run } = useSuspenseQuery(latestPrecheckQuery(clusterId))
  const { data: setup } = useSuspenseQuery(latestSetupQuery(clusterId))
  const { data: rollback } = useSuspenseQuery(latestRollbackQuery(clusterId))
  const [started, setStarted] = useState<Started>()
  // Which step a rollback just removed, to say so: the checks' takes their row with it
  const [rolledBack, setRolledBack] = useState<Rollback['step']>()

  // The log takes whatever height the settings and the rows above it leave
  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <Settings cluster={cluster} />
      {run ? (
        <Runs
          key={cluster.id}
          cluster={cluster}
          run={run}
          setup={setup}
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
        <Announcement
          message={
            rolledBack === 'checks'
              ? 'Rollback finished: the node checks are removed, as if they never ran.'
              : 'Rollback finished: every node is as it was before setup, and the setup is removed.'
          }
        />
      ) : null}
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
    { term: 'kubectl', value: kubectlUsers(cluster) },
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
      <Button type="button" onClick={checkNodes} disabled={pending}>
        {pending ? 'Starting…' : 'Check nodes'}
      </Button>
      <FormErrors title="Couldn't start the checks." errors={error ? [error] : []} />
    </div>
  )
}

// A run as last fetched has its results, but the stream knows its status first
function displayStatus(fetched: RunStatus, streamed: RunStatus | undefined): RunStatus {
  if (isFinished(fetched) || !streamed) return fetched
  // Finished on the stream while its results load: still running, for a moment
  return isFinished(streamed) ? 'running' : streamed
}

type Step = 'checks' | 'setup'

// The latest check and setup, each with its row, and the log of whichever the person follows
function Runs({
  cluster,
  run,
  setup,
  rollback: latestRollback,
  started,
  onStarted,
  onRolledBack,
}: {
  cluster: Cluster
  run: PrecheckRun
  setup: SetupRun | null
  rollback: Rollback | null
  started: Started | undefined
  onStarted: (started: Started) => void
  onRolledBack: (step: Rollback['step']) => void
}) {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  // A rollback shows while it waits, runs or has failed, until its step runs again; one that's done removed its step
  const since = latestRollback?.step === 'setup' ? setup?.createdAt : run.createdAt
  const rollback =
    latestRollback && latestRollback.status !== 'done' && since && Date.parse(latestRollback.createdAt) > Date.parse(since)
      ? latestRollback
      : null
  const checksLog = useRunLog(getStreamPrecheckLogsUrl(run.id), () => {
    void queryClient.invalidateQueries({ queryKey: latestPrecheckQuery(cluster.id).queryKey })
  })
  const setupLog = useRunLog(setup ? getStreamSetupLogsUrl(setup.id) : null, () => {
    void queryClient.invalidateQueries({ queryKey: latestSetupQuery(cluster.id).queryKey })
  })
  const rollbackLog = useRunLog(rollback ? getStreamRollbackLogsUrl(rollback.id) : null, (end) => {
    if (end === 'done' && rollback) onRolledBack(rollback.step)
    // Done, it removed its step; either way, what's left of the step changed
    const refresh = () => {
      void queryClient.invalidateQueries({ queryKey: latestRollbackQuery(cluster.id).queryKey })
      void queryClient.invalidateQueries({ queryKey: latestSetupQuery(cluster.id).queryKey })
      void queryClient.invalidateQueries({ queryKey: latestPrecheckQuery(cluster.id).queryKey })
    }
    if (end !== 'done' || !rollback?.thenDelete) return refresh()
    // On the way to deleting the cluster: the last rollback takes it with it, one before that queues the next
    getCluster(cluster.id).then(refresh, (err: unknown) => {
      if (err instanceof ApiError && err.status === 404) void navigate({ to: '/clusters', search: { deleted: cluster.name } })
      else refresh()
    })
  })
  const status = displayStatus(run.status, checksLog.status)
  const setupStatus = setup ? displayStatus(setup.status, setupLog.status) : undefined
  const rollbackStatus = rollback ? displayStatus(rollback.status, rollbackLog.status) : undefined
  const settingUp = setupStatus === 'queued' || setupStatus === 'running'
  const rollingBack = rollbackStatus === 'queued' || rollbackStatus === 'running'
  const totals = tally(run.nodes.flatMap((n) => n.results))
  const checked = new Set(run.nodes.map((n) => n.nodeId))
  // What the server asks of a setup and a rollback, so their buttons only show when they would start one
  const canSetUp =
    status === 'done' && totals.failed === 0 && cluster.nodes.every((n) => checked.has(n.id)) && !settingUp && !rollingBack
  const canRollBackSetup = !!setup && isFinished(setupStatus) && isFinished(status) && !rollingBack
  // The checks once nothing rests on them: a setup is rolled back first
  const canRollBackChecks = !setup && isFinished(status) && !rollingBack

  // The latest run's log shows until the person picks another; a new run shows its own
  const times: [LogView, string | undefined][] = [
    ['checks', run.createdAt],
    ['setup', setup?.createdAt],
    ['rollback', rollback?.createdAt],
  ]
  const latest = times.reduce((a, b) => (b[1] && Date.parse(b[1]) > Date.parse(a[1]!) ? b : a))[0]
  const runs = `${run.id}/${setup?.id ?? ''}/${rollback?.id ?? ''}`
  const views: LogView[] = [...(rollback ? (['rollback'] as const) : []), ...(setup ? (['setup'] as const) : []), 'checks']
  // A log picked before a reload holds for the runs there are when the page opens
  const { log } = Route.useSearch()
  const write = useSearchWriter()
  const [picked, setPicked] = useState(() => (log ? { view: log, runs } : undefined))
  const pick = picked?.runs === runs && views.includes(picked.view) ? picked.view : undefined
  const view = pick ?? latest
  // The URL forgets a pick that has lapsed, as the page does
  useEffect(() => {
    if (log && !pick) write((search) => ({ ...search, log: undefined }))
  }, [log, pick, write])

  // The latest step's row is open and the other folded, as is a setup not yet started; what the person opens or folds
  // holds until the step changes. A rollback belongs to the row of the step it rolls back.
  const step: Step = latest === 'rollback' && rollback ? rollback.step : latest === 'setup' ? 'setup' : 'checks'
  const [toggled, setToggled] = useState<{ step: Step; checks?: boolean; setup?: boolean }>({ step })
  const mine = toggled.step === step ? toggled : undefined
  const checksOpen = mine?.checks ?? step === 'checks'
  const setupOpen = mine?.setup ?? (step === 'setup' || !setup)
  const toggle = (row: Step) => (open: boolean) =>
    setToggled((t) => ({ ...(t.step === step ? t : undefined), step, [row]: open }))
  const following =
    view === 'rollback' && rollback
      ? {
          log: rollbackLog,
          status: rollbackStatus!,
          label: 'Rollback log',
          what: 'rollback',
          start: rollback.startedAt ?? rollback.createdAt,
          id: rollback.id,
        }
      : view === 'setup' && setup
        ? { log: setupLog, status: setupStatus!, label: 'Setup log', what: 'setup', start: setup.startedAt ?? setup.createdAt, id: setup.id }
        : { log: checksLog, status, label: 'Node checks log', what: 'checks', start: run.startedAt ?? run.createdAt, id: run.id }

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
        open={checksOpen}
        onOpenChange={toggle('checks')}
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
          open={setupOpen}
          onOpenChange={toggle('setup')}
        />
      ) : null}
      <Announcement message={checksMessage(cluster, run, status, totals)} />
      {setup && setupStatus ? <Announcement message={setupMessage(cluster, setup, setupStatus)} /> : null}
      {rollback && rollbackStatus ? <Announcement message={rollbackMessage(cluster, rollback, rollbackStatus)} /> : null}
      <LogPanel
        cluster={cluster}
        lines={following.log.lines}
        connection={following.log.connection}
        status={following.status}
        start={following.start}
        label={following.label}
        what={following.what}
        fileName={`${cluster.name}-${{ setup: 'setup', rollback: 'setup-rollback' }[following.what] ?? 'node-checks'}-${following.id.slice(0, 8)}.log`}
        view={
          views.length > 1
            ? {
                current: view,
                options: views,
                onChange: (v) => {
                  setPicked({ view: v, runs })
                  write((search) => ({ ...search, log: v }))
                },
              }
            : undefined
        }
      />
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
    text = `${rollback.error ?? 'Something went wrong.'} The log says which fix couldn't be undone, and why. Fix that, then ${rollback.thenDelete ? `delete ${cluster.name} again from the clusters list, which` : 'roll back again: it'} picks up where it stopped.`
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
  const actions = isFinished(status) && !locked
  const rollBack = canRollBack ? (rollbackStatus === 'failed' ? 'Roll back again' : 'Roll back') : null
  const buttons = actions ? (issues.length > 0 ? 2 : 1) + (rollBack ? 1 : 0) : 0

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
        onOpenChange={onOpenChange}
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
          {rollBack ? <RollBackChecks cluster={cluster} label={rollBack} onStarted={onStarted} /> : null}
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
  if (status === 'running') {
    const then = rollback.thenDelete ? `, to delete ${cluster.name}` : ''
    return rollback.step === 'checks'
      ? `Rolling the node checks back${then}.`
      : `Rolling setup back on ${plural(cluster.nodes.length, 'node', 'nodes')}${then}.`
  }
  if (status === 'failed') return `Rollback failed. ${rollback.error ?? ''}`
  return rollback.step === 'checks'
    ? 'Rollback finished: the node checks are removed, as if they never ran.'
    : 'Rollback finished: every node is as it was before setup, and the setup is removed.'
}

// Says what happened at each turn of a run, without reading out every line of the log
function Announcement({ message }: { message: string }) {
  const ref = useRef<HTMLParagraphElement>(null)
  // A live region that appears with text already in it isn't announced reliably, so it fills in after mounting
  useEffect(() => {
    if (ref.current) ref.current.textContent = message
  }, [message])
  return <p ref={ref} role="status" className="sr-only" />
}

const logViewLabels: Record<LogView, string> = { rollback: 'Rollback', setup: 'Setup', checks: 'Checks' }

// A run's log as a table, which can be filtered, then copied or downloaded as shown. With a setup, it can show the
// setup's log, the checks', or a rollback's.
function LogPanel({
  cluster,
  lines,
  connection,
  status,
  start,
  label,
  what,
  fileName,
  view,
}: {
  cluster: Cluster
  lines: LogLine[]
  connection: LogConnection
  status: RunStatus
  // Times count from here, the start of the run, as in a build log
  start: string
  label: string
  // What runs, for the empty log: "checks", "setup" or "rollback"
  what: string
  fileName: string
  view?: { current: LogView; options: LogView[]; onChange: (view: LogView) => void }
}) {
  const search = Route.useSearch()
  const write = useSearchWriter()
  const [query, setQuery] = useState(String(search.filter ?? ''))
  const [wrap, setWrap] = useState(search.wrap ?? true)
  const names = new Map(cluster.nodes.map((n) => [n.id, n.name]))
  const rows: LogRow[] = lines.map((l) => ({
    id: l.id,
    time: l.time,
    level: l.level,
    source: l.nodeId ? (names.get(l.nodeId) ?? 'node') : undefined,
    message: l.message,
  }))
  const shown = rows.filter((r) => matchesFilter(r, query))
  const last = lines.at(-1)
  const longest = last ? formatOffset(last.time, start) : '00:00'

  let empty: ReactNode
  if (rows.length > 0) empty = <EmptyLog title="No matching lines" text="Clear the filter to see every line." />
  else if (status === 'queued') empty = <EmptyLog title="Waiting for output" text={`The log appears here as the ${what} runs.`} />
  else empty = <EmptyLog title="No lines yet" text="Velrod is connecting to the log." />

  return (
    // Short screens scroll the page rather than squeeze the log below a usable height
    <section aria-labelledby="log-heading" className="flex min-h-72 flex-1 flex-col">
      <h2 id="log-heading" className="sr-only">
        Log
      </h2>
      <div className="flex shrink-0 items-center gap-2 border-b px-4 py-2">
        {view ? (
          // One pressed at a time: which run's log shows
          <div role="group" aria-label="Which log" className="flex shrink-0 gap-0.5 rounded-lg border p-0.5">
            {view.options.map((v) => (
              <button
                key={v}
                type="button"
                aria-pressed={view.current === v}
                onClick={() => view.onChange(v)}
                className="rounded-md px-2.5 py-1 text-sm text-muted-foreground outline-hidden hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring aria-pressed:bg-muted aria-pressed:font-medium aria-pressed:text-foreground"
              >
                {logViewLabels[v]}
              </button>
            ))}
          </div>
        ) : null}
        <div className="relative min-w-0 flex-1">
          <SearchIcon
            aria-hidden="true"
            className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-muted-foreground"
          />
          <Input
            type="search"
            value={query}
            onChange={(e) => {
              const filter = e.target.value
              setQuery(filter)
              write((prev) => ({ ...prev, filter: filter ? searchValue(filter) : undefined }))
            }}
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
          onClick={() => downloadText(fileName, `${logsAsText(shown)}\n`)}
        >
          <DownloadIcon aria-hidden="true" />
        </Button>
      </div>
      <ConnectionNote connection={connection} />
      <LogTable
        rows={shown}
        label={label}
        formatTime={(time) => formatOffset(time, start)}
        timeChars={longest.length}
        sourceChars={Math.max(0, ...rows.map((r) => r.source?.length ?? 0))}
        highlight={query}
        wrap={wrap}
        onWrapChange={(next) => {
          setWrap(next)
          write((prev) => ({ ...prev, wrap: next ? undefined : false }))
        }}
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

