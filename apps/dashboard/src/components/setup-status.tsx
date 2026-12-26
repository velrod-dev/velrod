import { useQuery, useQueryClient } from '@tanstack/react-query'
import { CircleCheckIcon, CircleDashedIcon, CircleXIcon, ClockIcon, LoaderCircleIcon } from 'lucide-react'
import { Fragment, useEffect, useRef, type ReactNode } from 'react'
import { useStartSetup, useStartSetupRollback, type Cluster, type Rollback, type SetupRun, type SetupStage } from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { NodeLink } from '@/components/node-links'
import { Operate } from '@/components/operate'
import { RequestedBy } from '@/components/requested-by'
import { StatusRow } from '@/components/status-row'
import type { RunStatus } from '@/hooks/use-run-log'
import { plural } from '@/lib/clusters'
import { duration, finishedFormat, nameList } from '@/lib/format'
import { checkedOnly } from '@/lib/nodes'
import { latestPrecheckQuery } from '@/lib/prechecks'
import { latestRollbackQuery } from '@/lib/rollbacks'
import { latestSetupQuery, runtimeSteps } from '@/lib/setups'
import { noError } from '@/lib/states'
import { cn } from '@/lib/utils'
import { volumeNames, volumesQuery } from '@/lib/volumes'

// The kubeconfig kubeadm init writes for the cluster's admin, which only root can read
const adminConf = '/etc/kubernetes/admin.conf'

// Who runs kubectl on the control plane now it's set up, and how
function kubectlAccess(cluster: Cluster) {
  const controlPlane = cluster.nodes.find((n) => n.role === 'control-plane')
  const name = controlPlane?.name ?? 'the control plane'
  const user = controlPlane?.sshUser
  if (cluster.kubectlForSshUser && user === 'root') return `On ${name}, root runs kubectl with its own copy of the admin kubeconfig, in ~/.kube/config.`
  const root = `On ${name}, root runs kubectl with KUBECONFIG=${adminConf}`
  return cluster.kubectlForSshUser && user ? `${root}, and ${user} can run it too, with its own copy in ~/.kube/config.` : `${root}.`
}

// What each stage does, as the server does it, and on which nodes: every node gets its packages, then the control
// plane creates the cluster
function setupStages(cluster: Cluster) {
  const version = cluster.kubernetesVersion
  const controlPlane = cluster.nodes.find((n) => n.role === 'control-plane')
  const workers = cluster.nodes.filter((n) => n.role === 'worker')
  const runtime = runtimeSteps(cluster)
  const networks = `the Pod network ${cluster.podNetworkCidr}, the Service network ${cluster.serviceCidr} and the DNS domain ${cluster.dnsDomain}`
  return [
    {
      title: 'Packages, on every node',
      steps: [
        ...runtime,
        `Adds the Kubernetes project's apt repository for ${version}, unless it's there already.`,
        `Installs kubelet, kubeadm and kubectl ${version} from it, with crictl, and holds the three at that version, so upgrades leave them to kubeadm.`,
        'Makes sure the kubelet starts at boot. It stays stopped until kubeadm sets the node up.',
      ],
    },
    {
      title: `Control plane, on ${controlPlane?.name ?? 'the control plane'}`,
      steps: [
        `Pulls the control plane's images, then creates the cluster with kubeadm init, from a config Velrod writes: the node's name and runtime, Kubernetes ${version}, ${networks}${cluster.controlPlaneEndpoint ? `, and ${cluster.controlPlaneEndpoint} as the control plane endpoint` : ''}.`,
        `Advertises the API server on ${controlPlane?.internalIp ?? "the address of the node's default route"}. Its certificate also names ${controlPlane?.address ?? 'the node'}, the address Velrod reaches the node at.`,
        cluster.scheduleOnControlPlane
          ? "Leaves off kubeadm's taint, so workloads run on the control plane too."
          : "Keeps kubeadm's taint, so workloads stay off the control plane.",
        "Keeps the join token kubeadm init makes out of the log, and deletes it once the control plane is ready, since anyone holding it could join a node. Velrod makes one for the workers when they join.",
        'Waits for etcd, the API server, the controller manager and the scheduler to be ready. Until a Pod network is installed, the node shows as NotReady.',
        cluster.kubectlForSshUser && controlPlane
          ? `Gives ${controlPlane.sshUser} a copy of the admin kubeconfig, in ~/.kube/config, readable by it alone, so it can run kubectl. One it had there is kept beside it, and put back on rollback.`
          : `Leaves kubectl to root, which runs it with KUBECONFIG=${adminConf}, as the cluster's settings ask.`,
      ],
    },
    {
      title: `Pod network, on ${controlPlane?.name ?? 'the control plane'}`,
      steps: [
        ...(cluster.cni === 'cilium'
          ? [
              "Downloads Helm's latest release, checks it against its published SHA-256 sum, and renders the chart of Cilium's latest release with it. Helm goes once it's done.",
              `Sets ipam.mode=kubernetes, so Pods get their addresses from the cluster's Pod network, ${cluster.podNetworkCidr}, and has Hubble's certificates made in the cluster, so no private key is recorded.`,
              'Applies what Helm rendered with kubectl.',
            ]
          : [
              `Downloads the manifest of Flannel's latest release from GitHub, sets its network to the cluster's Pod network, ${cluster.podNetworkCidr}, and applies it with kubectl.`,
            ]),
        `Waits for ${controlPlane?.name ?? 'the control plane'} to be Ready, and CoreDNS with it.`,
      ],
    },
    ...(workers.length > 0
      ? [
          {
            title: `Join, on ${nameList(workers.map((n) => n.name))}`,
            steps: [
              `Waits for the control plane, then has it create a join token, which lasts an hour at most and goes once ${workers.length === 1 ? 'the worker has' : 'the workers have'} joined.`,
              "Joins with kubeadm join, from a config with the token in it, which stays out of the log, and the control plane's CA pinned.",
              `Waits for ${workers.length === 1 ? 'the worker' : 'each worker'} to be Ready, with no taint keeping Pods off it, then rebalances CoreDNS across the nodes, moving its Pods one at a time.`,
            ],
          },
        ]
      : []),
  ]
}

// The cluster's Pod network, by name
const networkNames: Record<Cluster['cni'], string> = { flannel: 'Flannel', cilium: 'Cilium' }

/**
 * The Setup row: where the cluster's setup is, each node's stages, and what they changed. It starts a setup, or another
 * after one failed, and rolls setup back, each once a dialog that says what changes on every node is confirmed.
 */
export function SetupStatus({
  cluster,
  run,
  status,
  rollback,
  rollbackStatus,
  canSetUp,
  canRollBack,
  focus,
  onStarted,
  open,
  onOpenChange,
}: {
  cluster: Cluster
  // The latest setup, or null before the first
  run: SetupRun | null
  status: RunStatus | undefined
  // A rollback of it waiting, running or failed; one that's done removed the setup with it
  rollback: Rollback | null
  rollbackStatus: RunStatus | undefined
  // The checks allow a setup now: they passed, cover every node, and nothing runs
  canSetUp: boolean
  // The setup has finished, and nothing runs, so it can be rolled back
  canRollBack: boolean
  // Moves focus to the row each time it changes, as useStarted counts
  focus: number
  onStarted: () => void
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  const names = new Map(cluster.nodes.map((n) => [n.id, n.name]))
  // Takes focus when a setup starts from the dialog, whose button then goes away
  const summaryRef = useRef<HTMLElement>(null)
  useEffect(() => {
    if (focus) summaryRef.current?.focus()
  }, [focus])

  const failedNodes = (run?.nodes ?? []).filter((n) => n.stages.some((s) => s.status === 'failed')).map((n) => names.get(n.nodeId) ?? 'node')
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
    // Every node shows rolling back now, so which have setup to undo is the log's to say
    title = 'Rolling setup back'
    text = rollback.thenDelete
      ? `Velrod undoes every change setup made on each node, newest first, and the log shows each one. Then it rolls the node checks back, undoing the fixes they ran, and deletes ${cluster.name}.`
      : 'Velrod undoes every change setup made on each node, newest first, and the log shows each one. Once every node is as it was, the setup is removed, as if it never ran.'
  } else if (rollback && rollbackStatus === 'failed') {
    icon = <CircleXIcon aria-hidden="true" className="size-4 text-destructive" />
    title = "Setup isn't rolled back"
    text = `${rollback.error ?? noError} The table shows what's left to undo, and the log why it stopped. Fix that, then ${rollback.thenDelete ? `delete ${cluster.name} again from the clusters list, which` : 'roll back again: it'} picks up where it stopped.`
  } else if (!run || !status) {
    icon = <CircleDashedIcon aria-hidden="true" className="size-4 text-muted-foreground" />
    title = 'Ready to set up'
    text = `Every node passed its checks. Setup installs each node's container runtime, kubelet, kubeadm and kubectl, then creates the cluster on the control plane with kubeadm init, installs ${networkNames[cluster.cni]} as its Pod network${cluster.nodes.length > 1 ? ', and joins the workers' : ''}.`
  } else if (status === 'queued') {
    icon = <ClockIcon aria-hidden="true" className="size-4 text-muted-foreground" />
    title = 'Waiting for the worker'
    text = "Setup starts once Velrod's worker picks it up. If it doesn't, make sure velrod worker is running."
  } else if (status === 'running') {
    icon = <LoaderCircleIcon aria-hidden="true" className="size-4 text-muted-foreground motion-safe:animate-spin" />
    title = `Setting up ${nodes}`
    text = 'The nodes are set up at the same time. The table shows where each one is, and the log each command it runs.'
  } else if (status === 'failed') {
    icon = <CircleXIcon aria-hidden="true" className="size-4 text-destructive" />
    title = failedNodes.length > 0 ? `${nameList(failedNodes)} ${failedNodes.length === 1 ? "isn't" : "aren't"} set up` : "Setup couldn't run"
    text = `${run.error ?? noError} The table says where each node stopped, and the log why. Fix that, then try again: each stage only changes what still needs changing.`
  } else {
    icon = <CircleCheckIcon aria-hidden="true" className="size-4 text-success" />
    title = 'The cluster is up'
    const runtime =
      cluster.containerRuntime === 'cri-o'
        ? `CRI-O ${cluster.kubernetesVersion} runs on every node, with the systemd cgroup driver`
        : "containerd and runc from their projects' latest releases run on every node, with containerd's CRI service on and the systemd cgroup driver"
    const controlPlane = cluster.nodes.find((n) => n.role === 'control-plane')?.name ?? 'the control plane'
    const workers = cluster.nodes.filter((n) => n.role === 'worker').map((n) => n.name)
    const ready = workers.length > 0 ? `${nameList([controlPlane, ...workers])} are Ready, and so is CoreDNS` : `${controlPlane} is Ready, and so is CoreDNS`
    text = `${runtime}, beside kubelet, kubeadm and kubectl ${cluster.kubernetesVersion}, held at that version. kubeadm init created the cluster on ${controlPlane}, and ${networkNames[cluster.cni]} connects its Pods: ${ready}. ${kubectlAccess(cluster)}`
  }
  const finished = run && (status === 'done' || status === 'failed') && run.startedAt && run.finishedAt
  // A new setup starts once the checks allow it, before the first or after one that failed
  const action = canSetUp && (!run || status === 'failed') ? (run ? 'Try again' : 'Set up cluster') : null
  const rollBack = canRollBack ? (rollbackStatus === 'failed' ? 'Roll back again' : 'Roll back') : null

  return (
    <StatusRow
      label="Setup"
      icon={icon}
      title={title}
      open={open}
      onOpenChange={onOpenChange}
      summaryRef={summaryRef}
      actions={
        <>
          {rollBack ? (
            <RollBackSetup
              cluster={cluster}
              // The Upgrade row has a Roll back too, so the name says which
              label={
                <>
                  {rollBack}
                  <span className="sr-only"> setup</span>
                </>
              }
              onStarted={onStarted}
            />
          ) : null}
          {action ? <StartSetup cluster={cluster} label={action} primary={!run} onStarted={onStarted} /> : null}
        </>
      }
    >
      <div className="flex flex-col gap-3 text-sm">
        <div className="flex flex-col gap-0.5 text-muted-foreground">
          <p>{text}</p>
          {finished ? (
            <p>
              {status === 'done' ? 'Set up ' : 'Stopped '}
              <time dateTime={run.finishedAt}>{finishedFormat.format(new Date(run.finishedAt!))}</time>, in{' '}
              {duration(run.startedAt!, run.finishedAt!)}.
            </p>
          ) : null}
          <RequestedBy run={run} rollback={rollback} />
        </div>
        {run ? <StageTable run={run} nodes={cluster.nodes} undoing={!!rollback} linkNodes /> : null}
      </div>
    </StatusRow>
  )
}

const stageStatusLabels: Record<SetupStage['status'], string> = { pending: 'Waiting', running: 'Running', done: 'Done', failed: 'Failed' }

const stageIcons: Record<SetupStage['status'], ReactNode> = {
  pending: <ClockIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-muted-foreground" />,
  running: <LoaderCircleIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-muted-foreground motion-safe:animate-spin" />,
  done: <CircleCheckIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-success" />,
  failed: <CircleXIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-destructive" />,
}

// Each node down the side, each stage across the top, in columns of one width: where it is, and what it changed, or
// during a rollback, what's left to undo. A stage a node doesn't go through says so, and why one failed takes the whole
// width under its node. Where that's too narrow, each node's stages stack under its name instead. linkNodes links each
// name to its node's page.
export function StageTable({
  run,
  nodes,
  undoing,
  linkNodes = false,
  first,
  caption = "Each node's setup stages",
}: {
  run: SetupRun
  nodes: Cluster['nodes']
  undoing: boolean
  linkNodes?: boolean
  // The stage every node goes through before any goes on, whichever nodes have it
  first?: string
  caption?: string
}) {
  const stages = stageColumns(run).sort((a, b) => Number(b.stage === first) - Number(a.stage === first))
  return (
    <div className="@container">
      <table className="w-full max-w-4xl table-fixed border-separate border-spacing-0 text-sm @max-xl:block">
        <caption className="sr-only">{caption}</caption>
        <thead className="@max-xl:hidden">
          <tr>
            <th scope="col" className="w-40 border-b pe-4 pb-1.5 text-start font-medium text-muted-foreground">
              Node
            </th>
            {stages.map((s) => (
              <th key={s.stage} scope="col" className="border-b pb-1.5 text-start font-medium text-muted-foreground">
                {s.title}
              </th>
            ))}
          </tr>
        </thead>
        <tbody className="@max-xl:block">
          {run.nodes.map((n) => {
            const node = nodes.find((c) => c.id === n.nodeId)
            const failed = n.stages.find((s) => s.error)
            const cell = cn('py-2 pe-4 align-top', !failed && 'border-b')
            return (
              <Fragment key={n.nodeId}>
                <tr className="@max-xl:block @max-xl:border-b @max-xl:py-2">
                  <th
                    scope="row"
                    className={cn(cell, 'text-start font-normal wrap-anywhere @max-xl:block @max-xl:border-0 @max-xl:p-0 @max-xl:font-medium')}
                  >
                    {node && linkNodes ? <NodeLink node={node} /> : (node?.name ?? 'node')}
                  </th>
                  {stages.map((column) => {
                    const s = n.stages.find((st) => st.stage === column.stage)
                    // Stacked, a node lists only its own stages
                    return s ? (
                      <td key={column.stage} className={cn(cell, '@max-xl:block @max-xl:border-0 @max-xl:pt-1.5 @max-xl:pb-0')}>
                        {/* The column's title, which the stacked layout has no header row for */}
                        <p className="hidden text-muted-foreground @max-xl:block">{s.title}</p>
                        <StageCell stage={s} undoing={undoing} />
                      </td>
                    ) : (
                      <td key={column.stage} className={cn(cell, 'text-muted-foreground @max-xl:hidden')}>
                        Not on this node
                      </td>
                    )
                  })}
                </tr>
                {failed ? (
                  <tr className="@max-xl:hidden">
                    <td colSpan={stages.length + 1} className="border-b pb-2 text-destructive wrap-anywhere">
                      {failed.title}: {failed.error}
                    </td>
                  </tr>
                ) : null}
              </Fragment>
            )
          })}
        </tbody>
      </table>
    </div>
  )
}

// Every stage any node goes through, in an order that keeps each node's: the control plane's first, then a stage only
// workers have goes before the next one they share, or last, as a worker's join does after the control plane's stages
function stageColumns(run: SetupRun) {
  const columns: SetupStage[] = []
  for (const n of run.nodes) {
    n.stages.forEach((stage, i) => {
      if (columns.some((c) => c.stage === stage.stage)) return
      const next = n.stages.slice(i + 1).findIndex((later) => columns.some((c) => c.stage === later.stage))
      const at = next < 0 ? columns.length : columns.findIndex((c) => c.stage === n.stages[i + 1 + next].stage)
      columns.splice(at, 0, stage)
    })
  }
  return columns
}

function StageCell({ stage, undoing }: { stage: SetupStage; undoing: boolean }) {
  const changes = stage.changes.length
  return (
    <div className="flex items-start gap-1.5">
      {stageIcons[stage.status]}
      <div className="flex min-w-0 flex-col gap-1">
        <p>
          {stageStatusLabels[stage.status]}
          {changes === 0 && (undoing || stage.status === 'done') ? (
            <span className="text-muted-foreground">{undoing ? ', nothing left to undo' : ', nothing needed changing'}</span>
          ) : null}
        </p>
        {/* The table has a row of its own for it */}
        {stage.error ? <p className="hidden text-destructive wrap-anywhere @max-xl:block">{stage.error}</p> : null}
        {changes > 0 ? (
          <details className="group/changes">
            <summary className="w-fit cursor-pointer text-muted-foreground underline-offset-4 hover:underline">
              {undoing
                ? `${plural(changes, 'change', 'changes')} left to undo`
                : stage.status === 'failed'
                  ? `${plural(changes, 'change', 'changes')} before it stopped`
                  : plural(changes, 'change', 'changes')}
            </summary>
            <ul className="mt-1 flex list-disc flex-col gap-0.5 ps-5 text-muted-foreground">
              {stage.changes.map((c, i) => (
                <li key={i} className="wrap-anywhere">
                  {c.summary}
                </li>
              ))}
            </ul>
          </details>
        ) : null}
      </div>
    </div>
  )
}

// The button that starts a setup, and the dialog that says what it changes first. Nothing changes until it's confirmed.
function StartSetup({
  cluster,
  label,
  primary,
  onStarted,
}: {
  cluster: Cluster
  label: string
  primary: boolean
  onStarted: () => void
}) {
  const queryClient = useQueryClient()
  const start = useStartSetup()
  const nodes = plural(cluster.nodes.length, 'node', 'nodes')

  const confirm = () =>
    start.mutateAsync({ clusterId: cluster.id }, {
      onError: (err) => {
        // The checks or a setup moved on since the page loaded: it catches up, and the dialog says why
        if (err instanceof ApiError && err.status === 409) {
          void queryClient.invalidateQueries({ queryKey: latestPrecheckQuery(cluster.id).queryKey })
          void queryClient.invalidateQueries({ queryKey: latestSetupQuery(cluster.id).queryKey })
          void queryClient.invalidateQueries({ queryKey: latestRollbackQuery(cluster.id).queryKey })
        }
      },
    })

  return (
    <Operate>
      <ConfirmDialog
        label={label}
        variant={primary ? 'default' : 'outline'}
        title={`Set up ${cluster.name}?`}
        intro={`Velrod logs in to ${nodes} over SSH and does this, as root:`}
        confirm={`Set up ${nodes}`}
        errorTitle="Setup didn't start."
        onConfirm={confirm}
        onDone={(res) => {
          onStarted()
          queryClient.setQueryData(latestSetupQuery(cluster.id).queryKey, successData(res))
        }}
      >
        {setupStages(cluster).map((stage) => (
          <section key={stage.title} className="flex flex-col gap-1">
            <h2 className="font-medium">{stage.title}</h2>
            <ul className="flex list-disc flex-col gap-1 ps-5">
              {stage.steps.map((step) => (
                <li key={step}>{step}</li>
              ))}
            </ul>
          </section>
        ))}
        <p className="text-muted-foreground">
          It keeps a copy of any file it changes, and records every package it installs, upgrades, removes or holds, every
          directory it makes, and what kubeadm init, kubeadm join and the Pod network change, so setup can be undone.
        </p>
      </ConfirmDialog>
    </Operate>
  )
}

// The button that rolls setup back, and the dialog that says what that undoes first
function RollBackSetup({ cluster, label, onStarted }: { cluster: Cluster; label: ReactNode; onStarted: () => void }) {
  const queryClient = useQueryClient()
  const start = useStartSetupRollback()
  const { data: held = [] } = useQuery({ ...volumesQuery(), select: (list) => list.filter((v) => v.clusterId === cluster.id && v.made) })
  // Workers only checked so far, which no setup reached, have nothing to undo
  const nodes = plural(cluster.nodes.filter((n) => !checkedOnly.has(n.status)).length, 'node', 'nodes')

  const confirm = () =>
    start.mutateAsync({ clusterId: cluster.id }, {
      onError: (err) => {
        if (err instanceof ApiError && err.status === 409) {
          void queryClient.invalidateQueries({ queryKey: latestPrecheckQuery(cluster.id).queryKey })
          void queryClient.invalidateQueries({ queryKey: latestSetupQuery(cluster.id).queryKey })
          void queryClient.invalidateQueries({ queryKey: latestRollbackQuery(cluster.id).queryKey })
        }
      },
    })

  return (
    <Operate>
      <ConfirmDialog
        label={label}
        title={`Roll back setup on ${cluster.name}?`}
        intro={`Velrod logs in to ${nodes} over SSH and, as root, undoes every change setup made on each one, newest first:`}
        confirm={`Roll back ${nodes}`}
        destructive
        errorTitle="The rollback didn't start."
        onConfirm={confirm}
        onDone={(res) => {
          onStarted()
          queryClient.setQueryData(latestRollbackQuery(cluster.id).queryKey, successData(res))
        }}
      >
        <ul className="flex list-disc flex-col gap-1 ps-5">
          {held.length > 0 ? (
            <li>
              <strong className="font-medium">Deletes the data its services keep in volumes</strong>, which nothing brings back: {volumeNames(held)}.
            </li>
          ) : null}
          <li>
            Deletes the Pod network from the cluster, if setup installed one, then resets the control plane and the
            workers with kubeadm reset, where setup created or joined them, and removes what that leaves: the iptables rules
            of kube-proxy, the kubelet and the Pod network, its network links, routing rules, CNI files and mounts, and the
            cluster's images and directories. It puts back the kernel settings they changed, but for any the kernel keeps
            until the node restarts.
          </li>
          <li>
            Purges the packages setup installed, once apt confirms nothing else on the node needs them, and reinstalls the
            ones it removed, at the versions they were.
          </li>
          <li>Releases the holds setup placed, and turns off the services it turned on.</li>
          <li>
            Puts back the files setup replaced, from the copies it kept, and removes the files it created, containerd's
            and runc's among them, then the directories it made, once they're empty again.
          </li>
          <li>
            Stops {cluster.containerRuntime === 'cri-o' ? 'CRI-O' : 'containerd'} and removes the data it keeps, unless it
            was there before setup. Directories that were there before stay, even those its packages used.
          </li>
        </ul>
        <p className="text-muted-foreground">
          Once every node is as it was, the setup is removed, as if it never ran, and the cluster is ready to set up again.
          If a node can't be rolled back, what's left stays recorded, and rolling back again picks up from there.
        </p>
      </ConfirmDialog>
    </Operate>
  )
}
