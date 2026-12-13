import { useQuery, useQueryClient } from '@tanstack/react-query'
import { CircleCheckIcon, CircleFadingArrowUpIcon, CircleXIcon, ClockIcon, LoaderCircleIcon, TriangleAlertIcon } from 'lucide-react'
import { useEffect, useId, useRef, useState, type ReactNode } from 'react'
import {
  useStartUpgrade,
  useStartUpgradeRollback,
  type Cluster,
  type Rollback,
  type UpgradeMode,
  type UpgradePlan,
  type UpgradeRun,
  type UpgradeWarning,
} from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'
import { Announcement } from '@/components/announcement'
import { ChoiceGroup, type Choice } from '@/components/choice-group'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { RequestedBy } from '@/components/requested-by'
import { StageTable } from '@/components/setup-status'
import { StatusRow } from '@/components/status-row'
import { Button } from '@/components/ui/button'
import { useAllowed } from '@/hooks/use-allowed'
import { displayStatus, type RunStatus } from '@/hooks/use-run-log'
import { plural } from '@/lib/clusters'
import { duration, finishedFormat, nameList } from '@/lib/format'
import { latestRollbackQuery } from '@/lib/rollbacks'
import { latestUpgradeQuery, release, upgradePlanQuery } from '@/lib/upgrades'

const modeWords: Record<UpgradeMode, string> = { 'one-at-a-time': 'one node at a time', 'all-at-once': 'every worker at once' }

const icons = {
  waiting: <ClockIcon aria-hidden="true" className="size-4 text-muted-foreground" />,
  busy: <LoaderCircleIcon aria-hidden="true" className="size-4 text-muted-foreground motion-safe:animate-spin" />,
  failed: <CircleXIcon aria-hidden="true" className="size-4 text-destructive" />,
  warning: <TriangleAlertIcon aria-hidden="true" className="size-4 text-warning" />,
  available: <CircleFadingArrowUpIcon aria-hidden="true" className="size-4 text-foreground" />,
  done: <CircleCheckIcon aria-hidden="true" className="size-4 text-success" />,
}

/**
 * The Upgrade row: the cluster's latest upgrade with each node's stages, or a rollback of it, and otherwise what
 * upgrading it would do, as the server reads it from the nodes. It starts an upgrade, or carries one on that stopped,
 * once a dialog with the mode and its warnings is confirmed, and rolls the latest back, once a dialog that says what's
 * lost is.
 */
export function UpgradeStatus({
  cluster,
  run,
  logStatus,
  rollback: latestRollback,
  rollbackStatus: latestRollbackStatus,
  idle,
  focus,
  onStarted,
  open,
  onOpenChange,
}: {
  cluster: Cluster
  // The latest upgrade, or null before the first, or once the last was rolled back, and the status its log reports
  run: UpgradeRun | null
  logStatus: RunStatus | undefined
  // The cluster's rollback waiting, running or failed, of whichever step; one that's done removed what it rolled back
  rollback: Rollback | null
  rollbackStatus: RunStatus | undefined
  // Nothing else of the cluster's waits or runs, so an upgrade or a rollback could start
  idle: boolean
  focus: boolean
  onStarted: () => void
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  const status = run ? displayStatus(run.status, logStatus) : undefined
  // Only a rollback of the upgrade is this row's
  const rollback = latestRollback?.step === 'upgrade' ? latestRollback : null
  const rollbackStatus = rollback ? latestRollbackStatus : undefined
  const summaryRef = useRef<HTMLElement>(null)
  const operate = useAllowed('operate')
  useEffect(() => {
    if (focus) summaryRef.current?.focus()
  }, [focus])
  // The plan, read only while it could lead to an upgrade
  const planned = idle && !rollback && (!run || status === 'done')
  const plan = useQuery({ ...upgradePlanQuery(cluster.id), enabled: planned })

  const { icon, title, text } = rowState(cluster, run, status, rollback, rollbackStatus, planned ? plan : undefined, operate)
  const finished =
    run && (status === 'done' || status === 'failed') && run.startedAt && run.finishedAt
      ? { run, from: run.startedAt, to: run.finishedAt }
      : null
  const target = planned && plan.data?.target && plan.data.problems.length === 0 ? plan.data : undefined
  const retry = idle && !rollback && run && status === 'failed'
  // Only the latest upgrade, finished, rolls back, while its backup is kept; again after a rollback that failed
  const rollBack =
    idle && run?.backupKept && (status === 'done' || status === 'failed') ? (rollback ? 'Roll back again' : 'Roll back') : null

  return (
    <>
      <StatusRow
        label="Upgrade"
        icon={icon}
        title={title}
        open={open}
        onOpenChange={onOpenChange}
        summaryRef={summaryRef}
        actions={
          // Reading the plan again changes nothing, so anyone may
          (operate && (rollBack || retry || target)) || plan.error ? (
            <>
              {operate && rollBack && run ? (
                <RollBackUpgrade
                  cluster={cluster}
                  run={run}
                  // Setup's row has a Roll back too, so the name says which
                  label={
                    <>
                      {rollBack}
                      <span className="sr-only"> the upgrade</span>
                    </>
                  }
                  onStarted={onStarted}
                />
              ) : null}
              {operate && retry && run ? <StartUpgrade cluster={cluster} retry={run} onStarted={onStarted} /> : null}
              {operate && target ? <StartUpgrade cluster={cluster} plan={target} onStarted={onStarted} /> : null}
              {plan.error && planned ? (
                <Button type="button" size="sm" variant="outline" onClick={() => void plan.refetch()} disabled={plan.isFetching}>
                  {plan.isFetching ? 'Reading…' : 'Read again'}
                </Button>
              ) : null}
            </>
          ) : undefined
        }
      >
        <div className="flex flex-col gap-3 text-sm">
          <div className="flex flex-col gap-0.5 text-muted-foreground">
            {typeof text === 'string' ? <p>{text}</p> : text}
            {finished ? (
              <p>
                {status === 'done' ? `Upgraded from Kubernetes ${release(finished.run.fromRelease)}, ${modeWords[finished.run.mode]}, ` : 'Stopped '}
                <time dateTime={finished.to}>{finishedFormat.format(new Date(finished.to))}</time>, in {duration(finished.from, finished.to)}.
              </p>
            ) : null}
            {run && !run.backupKept ? <p>A later upgrade replaced its backup, so it can't be rolled back.</p> : null}
            <RequestedBy run={run} rollback={rollback} />
          </div>
          {run ? <StageTable run={run} nodes={cluster.nodes} undoing={false} linkNodes /> : null}
        </div>
      </StatusRow>
      {run && status ? <Announcement message={upgradeMessage(run, status)} /> : null}
    </>
  )
}

// What a screen reader hears as an upgrade moves on
function upgradeMessage(run: UpgradeRun, status: RunStatus) {
  if (status === 'queued') return "Waiting for Velrod's worker to start the upgrade."
  if (status === 'running') return `Upgrading to Kubernetes ${release(run.toRelease)}.`
  if (status === 'failed') return `The upgrade stopped. ${run.error ?? ''}`
  return `Upgrade finished: every node runs Kubernetes ${release(run.toRelease)}.`
}

type RowState = { icon: ReactNode; title: string; text: ReactNode }

// A release's minor version, like 1.37 for 1.37.4
const minor = (r: string) => release(r).split('.').slice(0, 2).join('.')

// Where the row is: a rollback of the upgrade, then the upgrade, then, with neither under way, what the plan says
function rowState(
  cluster: Cluster,
  run: UpgradeRun | null,
  status: RunStatus | undefined,
  rollback: Rollback | null,
  rollbackStatus: RunStatus | undefined,
  plan: { data?: UpgradePlan; isPending: boolean; error: Error | null } | undefined,
  // Whether the reader may upgrade, so the text names the buttons only to those who have them
  operate: boolean,
): RowState {
  const waiting = (what: string): RowState => ({
    icon: icons.waiting,
    title: 'Waiting for the worker',
    text: `The ${what} starts once Velrod's worker picks it up. If it doesn't, make sure velrod worker is running.`,
  })
  if (rollback && rollbackStatus === 'queued') return waiting('rollback')
  if (rollback && run && rollbackStatus === 'running') {
    return {
      icon: icons.busy,
      title: `Rolling back to Kubernetes ${release(run.fromRelease)}`,
      text: `Velrod restores every node from the backup it took right before the upgrade: etcd from its snapshot, then each node's files and packages, and the log shows each step. The cluster's workloads stop until every node is Ready at ${release(run.fromRelease)}, and then the upgrade is removed.`,
    }
  }
  if (rollback && rollbackStatus === 'failed') {
    return {
      icon: icons.failed,
      title: "The upgrade isn't rolled back",
      text: `${rollback.error ?? 'Something went wrong.'} The log says why it stopped. Fix that, then roll back again: a node that's restored stays restored.`,
    }
  }
  if (run && status === 'queued') return waiting('upgrade')
  if (run && status === 'running') {
    return {
      icon: icons.busy,
      title: `Upgrading to Kubernetes ${release(run.toRelease)}`,
      text: `Every node is backed up first, then the control plane is upgraded, then the workers, ${modeWords[run.mode]}. The table shows where each node is, and the log each command it runs.`,
    }
  }
  if (run && status === 'failed') {
    const names = new Map(cluster.nodes.map((n) => [n.id, n.name]))
    const failed = run.nodes.filter((n) => n.stages.some((s) => s.status === 'failed')).map((n) => names.get(n.nodeId) ?? 'node')
    return {
      icon: icons.failed,
      title: failed.length > 0 ? `The upgrade stopped on ${nameList(failed)}` : "The upgrade couldn't run",
      text: operate
        ? `${run.error ?? 'Something went wrong.'} Try again carries on from where it stopped, to Kubernetes ${release(run.toRelease)}. Roll back restores the cluster as it was right before the upgrade.`
        : `${run.error ?? 'Something went wrong.'} An operator or admin can carry it on from where it stopped, to Kubernetes ${release(run.toRelease)}, or restore the cluster as it was right before it.`,
    }
  }

  // Done, or never run: what the plan says comes next
  const done = run ? `Upgraded to Kubernetes ${release(run.toRelease)}` : undefined
  if (!plan) {
    return {
      icon: done ? icons.done : icons.waiting,
      title: done ?? 'Upgrades wait for the cluster',
      text: "Once nothing else runs on the cluster's nodes, Velrod reads what an upgrade would do.",
    }
  }
  if (plan.isPending) {
    return { icon: icons.busy, title: done ?? 'Looking for a newer release', text: 'Velrod reads the cluster from its nodes over SSH, which takes a few seconds.' }
  }
  if (plan.error || !plan.data) {
    const why = plan.error instanceof ApiError ? (plan.error.problem?.detail ?? plan.error.message) : (plan.error?.message ?? '')
    return { icon: icons.failed, title: done ?? "Couldn't read the cluster", text: `${why} Read again once that's fixed.` }
  }
  const { release: now, target, problems } = plan.data
  const runs = now ? `${cluster.name} runs Kubernetes ${release(now)}.` : ''
  if (problems.length > 0) {
    return {
      icon: icons.warning,
      title: target ? `Kubernetes ${release(target)} can't be installed yet` : "Velrod can't upgrade the cluster yet",
      text: (
        <>
          {runs ? <p>{runs}</p> : null}
          <ul className="flex list-disc flex-col gap-1 pl-5">
            {problems.map((p) => (
              <li key={p}>{p}</li>
            ))}
          </ul>
        </>
      ),
    }
  }
  if (target) {
    const patch = now && minor(target) === minor(now)
    return {
      icon: icons.available,
      title: `Kubernetes ${release(target)} is available`,
      text: `${runs} ${
        patch
          ? "It's the newest patch release of its minor version, which the version skew policy has a cluster on before the next minor version."
          : "It's the next minor version's newest release: the version skew policy has a cluster go one minor version at a time."
      }`,
    }
  }
  return { icon: icons.done, title: done ?? 'Up to date', text: `${runs} It's the newest release Velrod upgrades it to.` }
}

// Warnings, each a line with its icon: a list, or inside a choice's label, which holds only phrasing content, spans
function Warnings({ warnings, inLabel = false }: { warnings: UpgradeWarning[]; inLabel?: boolean }) {
  const [List, Item] = inLabel ? (['span', 'span'] as const) : (['ul', 'li'] as const)
  return warnings.length > 0 ? (
    <List className="flex flex-col gap-1">
      {warnings.map((w) => (
        <Item key={w.message} className="flex items-start gap-1.5">
          <TriangleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-warning" />
          <span>{w.message}</span>
        </Item>
      ))}
    </List>
  ) : null
}

// The two modes as choices, each with what it does to the workloads, and the plan's warnings about it
function modeChoices(warnings: UpgradeWarning[]): Choice<UpgradeMode>[] {
  const of = (mode: UpgradeMode) => warnings.filter((w) => w.mode === mode)
  return [
    {
      value: 'one-at-a-time',
      label: 'One node at a time',
      description: (
        <span className="flex flex-col gap-1">
          <span>Drains each node in turn, so its workloads move to the other nodes and keep running. PodDisruptionBudgets are kept.</span>
          {' '}
          <Warnings warnings={of('one-at-a-time')} inLabel />
        </span>
      ),
    },
    {
      value: 'all-at-once',
      label: 'Every worker at once',
      description: (
        <span className="flex flex-col gap-1">
          <span>Faster: once the control plane is upgraded, every worker is drained and upgraded at the same time.</span>
          {' '}
          <Warnings warnings={of('all-at-once')} inLabel />
        </span>
      ),
    },
  ]
}

// What an upgrade does on each node, as the server does it
function upgradeSteps(cluster: Cluster, from: string, to: string) {
  const controlPlane = cluster.nodes.find((n) => n.role === 'control-plane')?.name ?? 'the control plane'
  const crio = cluster.containerRuntime === 'cri-o' && minor(from) !== minor(to) ? `, and CRI-O to ${minor(to)}, as its versions follow Kubernetes'` : ''
  return [
    `Backs every node up first: on ${controlPlane}, a snapshot of etcd; on every node, /etc/kubernetes, the kubelet's config, the apt sources and the packages' versions. Nothing changes until every node is backed up.`,
    `On ${controlPlane}, upgrades kubeadm to ${to}, checks the upgrade with kubeadm upgrade plan, then upgrades the control plane with kubeadm upgrade apply, which renews its certificates and upgrades CoreDNS and kube-proxy.`,
    'On each worker, upgrades kubeadm and kubectl, then the kubelet\'s config with kubeadm upgrade node.',
    `Drains each node, upgrades its kubelet${crio}, restarts it, waits for it to be Ready at ${to}, then lets Pods back on it. A node that was cordoned before stays cordoned.`,
  ]
}

// The button that starts an upgrade to the plan's target, or carries on one that stopped, and the dialog with the
// mode and what it does first. Nothing changes until it's confirmed.
function StartUpgrade({
  cluster,
  plan,
  retry,
  onStarted,
}: {
  cluster: Cluster
  onStarted: () => void
} & ({ plan: UpgradePlan; retry?: never } | { retry: UpgradeRun; plan?: never })) {
  const queryClient = useQueryClient()
  const start = useStartUpgrade()
  const [error, setError] = useState<string>()
  const formRef = useRef<HTMLFormElement>(null)
  const closeRef = useRef<() => void>(undefined)
  const id = useId()
  const from = release(plan?.release ?? retry?.fromRelease ?? '')
  const to = release(plan?.target ?? retry?.toRelease ?? '')
  const warnings = plan?.warnings ?? []

  const submit = (mode: UpgradeMode) => {
    setError(undefined)
    start.mutate(
      { clusterId: cluster.id, data: { mode } },
      {
        onSuccess: (res) => {
          onStarted()
          queryClient.setQueryData(latestUpgradeQuery(cluster.id).queryKey, successData(res))
          void queryClient.invalidateQueries({ queryKey: upgradePlanQuery(cluster.id).queryKey })
          closeRef.current?.()
        },
        onError: (err) => {
          // What the nodes run, or what runs on them, moved on since the page read it
          if (err instanceof ApiError && err.status === 409) {
            void queryClient.invalidateQueries({ queryKey: upgradePlanQuery(cluster.id).queryKey })
            void queryClient.invalidateQueries({ queryKey: latestUpgradeQuery(cluster.id).queryKey })
          }
          setError(err.problem?.detail ?? err.message)
        },
      },
    )
  }

  return (
    <ConfirmDialog
      label={retry ? 'Try again' : 'Upgrade'}
      variant={retry ? 'outline' : 'default'}
      title={retry ? `Carry on upgrading ${cluster.name} to Kubernetes ${to}?` : `Upgrade ${cluster.name} to Kubernetes ${to}?`}
      intro={
        retry
          ? 'Velrod picks up from where the upgrade stopped: stages that are done stay done, and the rest run again.'
          : `${cluster.name} runs Kubernetes ${from}. Velrod logs in to ${plural(cluster.nodes.length, 'node', 'nodes')} over SSH and upgrades them as kubeadm's docs do, as root.`
      }
      confirm={retry ? 'Carry on' : `Upgrade to ${to}`}
      pending={start.isPending}
      error={error}
      errorTitle="The upgrade didn't start."
      onOpen={() => {
        setError(undefined)
        formRef.current?.reset()
      }}
      onConfirm={(close) => {
        closeRef.current = close
        formRef.current?.requestSubmit()
      }}
    >
      <form
        ref={formRef}
        onSubmit={(e) => {
          e.preventDefault()
          submit(new FormData(e.currentTarget).get('mode') as UpgradeMode)
        }}
        className="flex flex-col gap-4"
      >
        <ChoiceGroup id={id} name="mode" legend="How to upgrade the nodes" choices={modeChoices(warnings)} defaultValue={retry?.mode ?? 'one-at-a-time'} />
        <Warnings warnings={warnings.filter((w) => !w.mode)} />
        {retry ? null : (
          <section className="flex flex-col gap-1">
            <h2 className="font-medium">What it does</h2>
            <ul className="flex list-disc flex-col gap-1 pl-5">
              {upgradeSteps(cluster, from, to).map((step) => (
                <li key={step}>{step}</li>
              ))}
            </ul>
          </section>
        )}
        <p className="text-muted-foreground">
          Rolling the upgrade back restores the backup, as the cluster was right before the upgrade: whatever changes in it
          after that is lost.
        </p>
      </form>
    </ConfirmDialog>
  )
}

// The button that rolls the latest upgrade back, and the dialog that says what that restores, and what's lost, first
function RollBackUpgrade({ cluster, run, label, onStarted }: { cluster: Cluster; run: UpgradeRun; label: ReactNode; onStarted: () => void }) {
  const queryClient = useQueryClient()
  const start = useStartUpgradeRollback()
  const [error, setError] = useState<string>()
  const from = release(run.fromRelease)

  const confirm = (close: () => void) => {
    setError(undefined)
    start.mutate(
      { clusterId: cluster.id },
      {
        onSuccess: (res) => {
          onStarted()
          queryClient.setQueryData(latestRollbackQuery(cluster.id).queryKey, successData(res))
          close()
        },
        onError: (err) => {
          if (err instanceof ApiError && err.status === 409) {
            void queryClient.invalidateQueries({ queryKey: latestUpgradeQuery(cluster.id).queryKey })
            void queryClient.invalidateQueries({ queryKey: latestRollbackQuery(cluster.id).queryKey })
          }
          setError(err.problem?.detail ?? err.message)
        },
      },
    )
  }

  return (
    <ConfirmDialog
      label={label}
      title={`Roll ${cluster.name} back to Kubernetes ${from}?`}
      intro={`Velrod restores every node from the backup it took right before the upgrade to ${release(run.toRelease)}.`}
      confirm={`Roll back to ${from}`}
      destructive
      pending={start.isPending}
      error={error}
      errorTitle="The rollback didn't start."
      onOpen={() => setError(undefined)}
      onConfirm={confirm}
    >
      <div className="flex items-start gap-2 rounded-lg border border-warning/40 bg-warning/10 p-3">
        <TriangleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-warning" />
        <p>
          <span className="font-medium">Everything changed in the cluster since the backup is lost.</span> Deployments,
          ConfigMaps, Secrets and anything else created, changed or deleted after it go back as they were. The workloads
          stop while the cluster is restored.
        </p>
      </div>
      <ul className="flex list-disc flex-col gap-1 pl-5">
        <li>Checks every node's backup first, and changes nothing if one is gone.</li>
        <li>Stops the API server, and restores etcd from its snapshot, with the etcd that took it.</li>
        <li>Puts back each node's /etc/kubernetes, kubelet config, apt sources and packages at Kubernetes {from}, and restarts its kubelet.</li>
        <li>Waits for every node to be Ready at {from}, then removes the backups and the upgrade, as if it never ran.</li>
      </ul>
    </ConfirmDialog>
  )
}
