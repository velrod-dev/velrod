import { useQueryClient } from '@tanstack/react-query'
import { CircleCheckIcon, CircleDashedIcon, CircleXIcon, ClockIcon, LoaderCircleIcon } from 'lucide-react'
import { useEffect, useRef, useState, type ReactNode } from 'react'
import { getGetNodeQueryKey, useStartNodeSetup, type Cluster, type Node, type SetupRun } from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { Fold } from '@/components/fold'
import { StageTable } from '@/components/setup-status'
import type { RunStatus } from '@/hooks/use-run-log'
import { duration, finishedFormat } from '@/lib/format'
import { latestNodePrecheckQuery } from '@/lib/prechecks'
import { latestNodeRollbackQuery } from '@/lib/rollbacks'
import { latestNodeSetupQuery, runtimeSteps } from '@/lib/setups'

/**
 * The Setup row of a node joining a cluster that's set up: where its own setup is, its stages, and what they changed.
 * It starts a setup, or another after one failed, once a dialog that says what changes on the node is confirmed.
 */
export function NodeSetupStatus({
  node,
  cluster,
  run,
  status,
  canSetUp,
  focus,
  onStarted,
}: {
  node: Node
  cluster: Cluster
  // The node's latest setup of its own, or null before the first
  run: SetupRun | null
  status: RunStatus | undefined
  // Its checks allow a setup now: they passed, and nothing runs
  canSetUp: boolean
  focus: boolean
  onStarted: () => void
}) {
  const [open, setOpen] = useState(true)
  // Takes focus when a setup starts from the dialog, whose button then goes away
  const summaryRef = useRef<HTMLElement>(null)
  useEffect(() => {
    if (focus) summaryRef.current?.focus()
  }, [focus])

  let icon: ReactNode
  let title: string
  let text: string
  if (!run || !status) {
    icon = <CircleDashedIcon aria-hidden="true" className="size-4 text-muted-foreground" />
    title = 'Ready to set up'
    text = `${node.name} passed its checks. Setup installs its container runtime, and kubelet, kubeadm and kubectl at the release ${cluster.name}'s API server runs, then joins it to ${cluster.name} with kubeadm join.`
  } else if (status === 'queued') {
    icon = <ClockIcon aria-hidden="true" className="size-4 text-muted-foreground" />
    title = 'Waiting for the worker'
    text = "Setup starts once Velrod's worker picks it up. If it doesn't, make sure velrod worker is running."
  } else if (status === 'running') {
    icon = <LoaderCircleIcon aria-hidden="true" className="size-4 text-muted-foreground motion-safe:animate-spin" />
    title = `Setting up ${node.name}`
    text = 'The table shows where it is, and the log each command it runs.'
  } else if (status === 'failed') {
    icon = <CircleXIcon aria-hidden="true" className="size-4 text-destructive" />
    title = `${node.name} isn't set up`
    text = `${run.error ?? 'Something went wrong.'} The table says where it stopped, and the log why. Fix that, then try again: each stage only changes what still needs changing.`
  } else {
    icon = <CircleCheckIcon aria-hidden="true" className="size-4 text-success" />
    title = `${node.name} has joined ${cluster.name}`
    const runtime =
      cluster.containerRuntime === 'cri-o'
        ? 'CRI-O runs on it, with the systemd cgroup driver'
        : "containerd and runc from their projects' latest releases run on it, with containerd's CRI service on and the systemd cgroup driver"
    text = `${runtime}, beside kubelet, kubeadm and kubectl at the release the API server runs, held there. It joined with kubeadm join, and is Ready, with no taint keeping Pods off it.`
  }
  const finished = run && (status === 'done' || status === 'failed') && run.startedAt && run.finishedAt
  // A new setup starts once the checks allow it, before the first or after one that failed
  const action = canSetUp && (!run || status === 'failed') ? (run ? 'Try again' : 'Set up node') : null

  return (
    <div className="relative shrink-0 border-b">
      <h2 className="sr-only">Setup</h2>
      <Fold
        label="Setup"
        summary={
          <span className="flex min-w-0 items-start gap-1.5">
            <span className="mt-0.5 shrink-0">{icon}</span>
            {title}
          </span>
        }
        open={open}
        onOpenChange={setOpen}
        summaryRef={summaryRef}
        // Room for the button pinned beside it, from sm up
        summaryClassName={action ? 'sm:pr-40' : undefined}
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
          </div>
          {run ? <StageTable run={run} nodes={cluster.nodes} undoing={false} /> : null}
        </div>
      </Fold>
      {action ? (
        // Pinned to the summary line, so the text below it can use the full width; on phones, in a row below it
        <div className="flex gap-2 px-4 pb-3 sm:absolute sm:top-1 sm:right-4 sm:p-0">
          <StartNodeSetup node={node} cluster={cluster} label={action} primary={!run} onStarted={onStarted} />
        </div>
      ) : null}
    </div>
  )
}

// The button that starts a node's setup, and the dialog that says what it changes first. Nothing changes until it's confirmed.
function StartNodeSetup({
  node,
  cluster,
  label,
  primary,
  onStarted,
}: {
  node: Node
  cluster: Cluster
  label: string
  primary: boolean
  onStarted: () => void
}) {
  const queryClient = useQueryClient()
  const start = useStartNodeSetup()
  const [error, setError] = useState<string>()
  const controlPlane = cluster.nodes.find((n) => n.role === 'control-plane')?.name ?? 'the control plane'

  const confirm = (close: () => void) => {
    setError(undefined)
    start.mutate(
      { nodeId: node.id },
      {
        onSuccess: (res) => {
          onStarted()
          queryClient.setQueryData(latestNodeSetupQuery(node.id).queryKey, successData(res))
          void queryClient.invalidateQueries({ queryKey: getGetNodeQueryKey(node.id) })
          close()
        },
        onError: (err) => {
          // The checks or a setup moved on since the page loaded: it catches up, and the dialog says why
          if (err instanceof ApiError && err.status === 409) {
            for (const queryKey of [
              latestNodePrecheckQuery(node.id).queryKey,
              latestNodeSetupQuery(node.id).queryKey,
              latestNodeRollbackQuery(node.id).queryKey,
              getGetNodeQueryKey(node.id),
            ]) {
              void queryClient.invalidateQueries({ queryKey })
            }
          }
          setError(err.problem?.detail ?? err.message)
        },
      },
    )
  }

  const stages = [
    {
      title: 'Packages',
      steps: [
        ...runtimeSteps(cluster),
        `Reads the Kubernetes release the API server runs, on ${controlPlane}: a kubelet must not be newer than the API server.`,
        "Adds the Kubernetes project's apt repository for that release's minor version, unless it's there already.",
        'Installs kubelet, kubeadm and kubectl at exactly that release, with crictl, going down to it if the node has a newer one, and holds the three there.',
        'Makes sure the kubelet starts at boot. It stays stopped until kubeadm join sets the node up.',
      ],
    },
    {
      title: 'Join',
      steps: [
        `Has ${controlPlane} create a join token, which lasts an hour at most and goes once ${node.name} has joined.`,
        "Joins with kubeadm join, from a config with the token in it, which stays out of the log, and the control plane's CA pinned.",
        `Waits for ${node.name} to be Ready, with no taint keeping Pods off it, then rebalances CoreDNS across the cluster's nodes, moving its Pods one at a time.`,
      ],
    },
  ]

  return (
    <ConfirmDialog
      label={label}
      variant={primary ? 'default' : 'outline'}
      title={`Set up ${node.name}?`}
      intro={`Velrod logs in to ${node.name} over SSH and does this, as root, to join it to ${cluster.name}:`}
      confirm={`Set up ${node.name}`}
      pending={start.isPending}
      error={error}
      errorTitle="Setup didn't start."
      onOpen={() => setError(undefined)}
      onConfirm={confirm}
    >
      {stages.map((stage) => (
        <section key={stage.title} className="flex flex-col gap-1">
          <h2 className="font-medium">{stage.title}</h2>
          <ul className="flex list-disc flex-col gap-1 pl-5">
            {stage.steps.map((step) => (
              <li key={step}>{step}</li>
            ))}
          </ul>
        </section>
      ))}
      <p className="text-muted-foreground">
        It keeps a copy of any file it changes, and records every package it installs, upgrades, removes or holds, every
        directory it makes, and what kubeadm join changes, so setup can be undone.
      </p>
    </ConfirmDialog>
  )
}
