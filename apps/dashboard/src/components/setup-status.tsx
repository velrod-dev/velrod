import { useQueryClient } from '@tanstack/react-query'
import { CircleCheckIcon, CircleDashedIcon, CircleXIcon, ClockIcon, LoaderCircleIcon } from 'lucide-react'
import { useEffect, useId, useRef, useState, type ReactNode } from 'react'
import { useStartSetup, type Cluster, type SetupRun, type SetupStage } from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'
import { Fold } from '@/components/fold'
import { FormErrors } from '@/components/form-field'
import { Button } from '@/components/ui/button'
import type { RunStatus } from '@/hooks/use-run-log'
import { plural } from '@/lib/clusters'
import { duration, finishedFormat, nameList } from '@/lib/format'
import { latestPrecheckQuery } from '@/lib/prechecks'
import { latestSetupQuery } from '@/lib/setups'

// What each stage does on each node, as the server does it: the same for every node of a cluster
function setupStages(cluster: Cluster) {
  const version = cluster.kubernetesVersion
  const runtime =
    cluster.containerRuntime === 'cri-o'
      ? [
          `Adds the CRI-O project's apt repository for Kubernetes ${version}, unless it's there already.`,
          `Installs CRI-O ${version} from it, which uses the systemd cgroup driver as it comes, and turns it on, now and at boot.`,
        ]
      : [
          "Removes the distribution's containerd and runc, and Docker's containerd.io, where they're installed.",
          "Downloads the latest releases of containerd and runc from their projects on GitHub, checks them against their published SHA-256 sums, and installs them under /usr/local, as containerd's guide does.",
          "Writes containerd's default config, with its CRI service on and the systemd cgroup driver, and starts it with the systemd unit from its release, now and at boot.",
        ]
  return [
    {
      title: 'Packages',
      steps: [
        ...runtime,
        `Adds the Kubernetes project's apt repository for ${version}, unless it's there already.`,
        `Installs kubelet, kubeadm and kubectl ${version} from it, and holds them at that version, so upgrades leave them to kubeadm.`,
        'Makes sure the kubelet starts at boot. It stays stopped until kubeadm sets the node up.',
      ],
    },
  ]
}

/**
 * The Setup row: where the cluster's setup is, each node's stages, and what they changed. It starts a setup, or another
 * after one failed, once a dialog that says what changes on every node is confirmed.
 */
export function SetupStatus({
  cluster,
  run,
  status,
  canSetUp,
  focus,
  onStarted,
  open,
  onOpenChange,
}: {
  cluster: Cluster
  // The latest setup, or null before the first
  run: SetupRun | null
  status: RunStatus | undefined
  // The checks allow a setup now: they passed, cover every node, and nothing runs
  canSetUp: boolean
  focus: boolean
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
  if (!run || !status) {
    icon = <CircleDashedIcon aria-hidden="true" className="size-4 text-muted-foreground" />
    title = 'Ready to set up'
    text = "Every node passed its checks. Setup installs each node's container runtime, then kubelet, kubeadm and kubectl; creating the cluster with kubeadm comes next."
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
    text = `${run.error ?? 'Something went wrong.'} The table says where each node stopped, and the log why. Fix that, then try again: each stage only changes what still needs changing.`
  } else {
    icon = <CircleCheckIcon aria-hidden="true" className="size-4 text-success" />
    title = 'Every node is ready for kubeadm'
    const runtime =
      cluster.containerRuntime === 'cri-o'
        ? `CRI-O ${cluster.kubernetesVersion} runs on every node, with the systemd cgroup driver`
        : "containerd and runc from their projects' latest releases run on every node, with containerd's CRI service on and the systemd cgroup driver"
    text = `${runtime}, beside kubelet, kubeadm and kubectl ${cluster.kubernetesVersion}, held at that version. Creating the cluster with kubeadm comes next.`
  }
  const finished = run && (status === 'done' || status === 'failed') && run.startedAt && run.finishedAt
  // A new setup starts once the checks allow it, before the first or after one that failed
  const action = canSetUp && (!run || status === 'failed') ? (run ? 'Try again' : 'Set up cluster') : null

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
        onOpenChange={onOpenChange}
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
          {run ? <StageTable run={run} names={names} /> : null}
        </div>
      </Fold>
      {action ? (
        // Pinned to the summary line, so the text below it can use the full width; on phones, in a row below it
        <div className="flex gap-2 px-4 pb-3 sm:absolute sm:top-1 sm:right-4 sm:p-0">
          <StartSetup cluster={cluster} label={action} primary={!run} onStarted={onStarted} />
        </div>
      ) : null}
    </div>
  )
}

const stageStatusLabels: Record<SetupStage['status'], string> = { pending: 'Waiting', running: 'Running', done: 'Done', failed: 'Failed' }

const stageIcons: Record<SetupStage['status'], ReactNode> = {
  pending: <ClockIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-muted-foreground" />,
  running: <LoaderCircleIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-muted-foreground motion-safe:animate-spin" />,
  done: <CircleCheckIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-success" />,
  failed: <CircleXIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-destructive" />,
}

// Each node down the side, each stage across the top, in columns of one width: where it is, and what it changed. Where
// that's too narrow, each node's stages stack under its name instead, each with its title.
function StageTable({ run, names }: { run: SetupRun; names: Map<string, string> }) {
  const stages = run.nodes[0]?.stages ?? []
  return (
    <div className="@container">
      <table className="w-full max-w-4xl table-fixed border-separate border-spacing-0 text-sm @max-xl:block">
        <caption className="sr-only">Each node's setup stages</caption>
        <thead className="@max-xl:hidden">
          <tr>
            <th scope="col" className="w-40 border-b pr-4 pb-1.5 text-left font-medium text-muted-foreground">
              Node
            </th>
            {stages.map((s) => (
              <th key={s.stage} scope="col" className="border-b pb-1.5 text-left font-medium text-muted-foreground">
                {s.title}
              </th>
            ))}
          </tr>
        </thead>
        <tbody className="@max-xl:block">
          {run.nodes.map((n) => (
            <tr key={n.nodeId} className="@max-xl:block @max-xl:border-b @max-xl:py-2">
              <th
                scope="row"
                className="border-b py-2 pr-4 text-left align-top font-normal @max-xl:block @max-xl:border-0 @max-xl:p-0 @max-xl:font-medium"
              >
                {names.get(n.nodeId) ?? 'node'}
              </th>
              {n.stages.map((s) => (
                <td key={s.stage} className="border-b py-2 pr-4 align-top @max-xl:block @max-xl:border-0 @max-xl:pt-1.5 @max-xl:pb-0">
                  {/* The column's title, which the stacked layout has no header row for */}
                  <p className="hidden text-muted-foreground @max-xl:block">{s.title}</p>
                  <StageCell stage={s} />
                </td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

function StageCell({ stage }: { stage: SetupStage }) {
  const changes = stage.changes.length
  return (
    <div className="flex items-start gap-1.5">
      {stageIcons[stage.status]}
      <div className="flex min-w-0 flex-col gap-1">
        <p>
          {stageStatusLabels[stage.status]}
          {stage.status === 'done' && changes === 0 ? <span className="text-muted-foreground">, nothing needed changing</span> : null}
        </p>
        {stage.error ? <p className="text-destructive wrap-anywhere">{stage.error}</p> : null}
        {changes > 0 ? (
          <details className="group/changes">
            <summary className="w-fit cursor-pointer text-muted-foreground underline-offset-4 hover:underline">
              {stage.status === 'failed' ? `${plural(changes, 'change', 'changes')} before it stopped` : plural(changes, 'change', 'changes')}
            </summary>
            <ul className="mt-1 flex list-disc flex-col gap-0.5 pl-5 text-muted-foreground">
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
  const dialogRef = useRef<HTMLDialogElement>(null)
  const cancelRef = useRef<HTMLButtonElement>(null)
  const titleId = useId()
  const start = useStartSetup()
  const [error, setError] = useState<string>()

  const open = () => {
    setError(undefined)
    dialogRef.current?.showModal()
    // React's autoFocus doesn't write the attribute showModal() looks for; Cancel is the safe choice
    cancelRef.current?.focus()
  }

  const confirm = () => {
    setError(undefined)
    start.mutate(
      { clusterId: cluster.id },
      {
        onSuccess: (res) => {
          onStarted()
          queryClient.setQueryData(latestSetupQuery(cluster.id).queryKey, successData(res))
          dialogRef.current?.close()
        },
        onError: (err) => {
          // The checks or a setup moved on since the page loaded: it catches up, and the dialog says why
          if (err instanceof ApiError && err.status === 409) {
            void queryClient.invalidateQueries({ queryKey: latestPrecheckQuery(cluster.id).queryKey })
            void queryClient.invalidateQueries({ queryKey: latestSetupQuery(cluster.id).queryKey })
          }
          setError(err.problem?.detail ?? err.message)
        },
      },
    )
  }

  return (
    <>
      <Button type="button" size="sm" variant={primary ? 'default' : 'outline'} onClick={open}>
        {label}
      </Button>
      <dialog
        ref={dialogRef}
        aria-labelledby={titleId}
        // Clicking outside closes it too, where browsers support closedby; Esc does everywhere
        {...({ closedby: 'any' } as object)}
        className="m-auto max-h-[min(40rem,calc(100dvh-2rem))] w-[min(34rem,calc(100%-2rem))] flex-col rounded-xl bg-popover text-sm text-popover-foreground ring-1 ring-foreground/10 backdrop:bg-black/50 open:flex"
      >
        <header className="flex shrink-0 flex-col gap-1 border-b px-5 py-4">
          <h1 id={titleId} className="text-base font-medium">
            Set up {cluster.name}?
          </h1>
          <p className="text-muted-foreground">
            Velrod logs in to {plural(cluster.nodes.length, 'node', 'nodes')} over SSH and does this on each one, as root:
          </p>
        </header>
        <div className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto px-5 py-4">
          {setupStages(cluster).map((stage) => (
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
            It keeps a copy of any file it changes and records every package it installs, upgrades, removes or holds, so
            setup can be undone. Creating the cluster with kubeadm comes next.
          </p>
        </div>
        <footer className="flex shrink-0 flex-col gap-3 border-t px-5 py-3">
          <FormErrors title="Setup didn't start." errors={error ? [error] : []} />
          <form method="dialog" className="flex flex-wrap justify-end gap-2">
            <Button ref={cancelRef} type="submit" variant="outline" disabled={start.isPending}>
              Cancel
            </Button>
            <Button type="button" onClick={confirm} disabled={start.isPending}>
              {start.isPending ? 'Starting…' : `Set up ${plural(cluster.nodes.length, 'node', 'nodes')}`}
            </Button>
          </form>
        </footer>
      </dialog>
    </>
  )
}
