import { useQuery, useQueryClient } from '@tanstack/react-query'
import { CheckIcon, CircleCheckIcon, CircleFadingArrowUpIcon, CircleXIcon, ClockIcon, GlobeIcon, LoaderCircleIcon, TriangleAlertIcon } from 'lucide-react'
import { useEffect, useId, useRef, useState, type ReactNode } from 'react'
import { useStartGateway, useStartGatewayRollback, type Cluster, type Gateway, type GatewayPlan, type GatewayPlanNode, type Rollback } from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'
import { Announcement } from '@/components/announcement'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { CopyButton } from '@/components/copy-button'
import { FieldErrorText } from '@/components/form-field'
import { Operate } from '@/components/operate'
import { RequestedBy } from '@/components/requested-by'
import { StageTable } from '@/components/setup-status'
import { StatusRow } from '@/components/status-row'
import { Button } from '@/components/ui/button'
import { useAllowed } from '@/hooks/use-allowed'
import { displayStatus, type RunStatus } from '@/hooks/use-run-log'
import { duration, finishedFormat, nameList } from '@/lib/format'
import { validForm } from '@/lib/forms'
import { gatewayPlanQuery, gatewayQuery, isPrivateAddress } from '@/lib/gateway'
import { latestRollbackQuery } from '@/lib/rollbacks'
import { noError } from '@/lib/states'
import { focusRing } from '@/lib/styles'
import { cn } from '@/lib/utils'

const icons = {
  off: <GlobeIcon aria-hidden="true" className="size-4 text-muted-foreground" />,
  waiting: <ClockIcon aria-hidden="true" className="size-4 text-muted-foreground" />,
  busy: <LoaderCircleIcon aria-hidden="true" className="size-4 text-muted-foreground motion-safe:animate-spin" />,
  failed: <CircleXIcon aria-hidden="true" className="size-4 text-destructive" />,
  warning: <TriangleAlertIcon aria-hidden="true" className="size-4 text-warning" />,
  outdated: <CircleFadingArrowUpIcon aria-hidden="true" className="size-4 text-foreground" />,
  on: <CircleCheckIcon aria-hidden="true" className="size-4 text-success" />,
}

/**
 * The Public traffic row: whether visitors reach the cluster, and at which addresses, with the run that brings it in or
 * changes its nodes, or the rollback that takes it out. Each starts once a dialog that says what it does is confirmed.
 */
export function GatewayStatus({
  cluster,
  gateway,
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
  gateway: Gateway
  // The status the latest run's log reports
  logStatus: RunStatus | undefined
  // The cluster's rollback waiting, running or failed, of whichever step; one that's done removed what it rolled back
  rollback: Rollback | null
  rollbackStatus: RunStatus | undefined
  // Nothing else of the cluster's waits or runs, so a run or a rollback could start
  idle: boolean
  focus: boolean
  onStarted: () => void
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  const run = gateway.run ?? null
  const status = run ? displayStatus(run.status, logStatus) : undefined
  // Only a rollback of the gateway is this row's
  const rollback = latestRollback?.step === 'gateway' ? latestRollback : null
  const rollbackStatus = rollback ? latestRollbackStatus : undefined
  const summaryRef = useRef<HTMLElement>(null)
  const operate = useAllowed('operate')
  useEffect(() => {
    if (focus) summaryRef.current?.focus()
  }, [focus])
  // Read only for those it could lead to something for
  const planned = idle && operate && !rollback
  const plan = useQuery({ ...gatewayPlanQuery(cluster.id), enabled: planned })

  const { icon, title, text } = rowState(cluster, gateway, status, rollback, rollbackStatus, planned ? plan : undefined, operate)
  const settled = gateway.installed && (status === 'done' || status === 'failed')
  const addresses = gateway.nodes.flatMap((n) => n.addresses)
  const finished = run && (status === 'done' || status === 'failed') && run.startedAt && run.finishedAt ? { from: run.startedAt, to: run.finishedAt } : null
  // What starting it would be called now
  const start = !gateway.on ? 'Turn on' : status === 'failed' ? 'Try again' : gateway.outdated ? 'Update' : 'Change nodes'

  return (
    <>
      <StatusRow
        label="Public traffic"
        icon={icon}
        title={title}
        open={open}
        onOpenChange={onOpenChange}
        summaryRef={summaryRef}
        actions={
          <>
            {idle && gateway.on ? <TurnOff cluster={cluster} again={!!rollback} onStarted={onStarted} /> : null}
            {planned && plan.data && plan.data.problems.length === 0 ? (
              <PickNodes cluster={cluster} gateway={gateway} plan={plan.data} label={start} onStarted={onStarted} />
            ) : null}
            {planned && (plan.error || (plan.data?.problems.length ?? 0) > 0) ? (
              <Button type="button" size="sm" variant="outline" onClick={() => void plan.refetch()} disabled={plan.isFetching}>
                {plan.isFetching ? 'Reading…' : 'Read again'}
              </Button>
            ) : null}
          </>
        }
      >
        <div className="flex flex-col gap-3 text-sm">
          <div className="flex flex-col gap-0.5 text-muted-foreground">
            {typeof text === 'string' ? <p>{text}</p> : text}
            {finished ? (
              <p>
                {status === 'done' ? 'Finished ' : 'Stopped '}
                <time dateTime={finished.to}>{finishedFormat.format(new Date(finished.to))}</time>, in {duration(finished.from, finished.to)}.
              </p>
            ) : null}
            <RequestedBy run={run} rollback={rollback} />
          </div>
          {settled && addresses.length > 0 && !rollback ? <Addresses cluster={cluster} gateway={gateway} /> : null}
          {run ? <StageTable run={run} nodes={cluster.nodes} undoing={false} linkNodes first="ports" caption="Each node's stages" /> : null}
        </div>
      </StatusRow>
      {run && status ? <Announcement message={runMessage(run.error, status)} /> : null}
    </>
  )
}

// What a screen reader hears as a run moves on
function runMessage(error: string | undefined, status: RunStatus) {
  if (status === 'queued') return "Waiting for Velrod's worker to bring public traffic in."
  if (status === 'running') return 'Bringing public traffic in.'
  if (status === 'failed') return `Public traffic isn't in. ${error ?? ''}`
  return 'Finished: the cluster takes public traffic.'
}

const namesOf = (cluster: Cluster, gateway: Gateway) => {
  const names = new Map(cluster.nodes.map((n) => [n.id, n.name]))
  return gateway.nodes.map((n) => names.get(n.id) ?? 'node')
}

// Where the row is: a rollback, then a run, then what's there, or could be
function rowState(
  cluster: Cluster,
  gateway: Gateway,
  status: RunStatus | undefined,
  rollback: Rollback | null,
  rollbackStatus: RunStatus | undefined,
  plan: { data?: GatewayPlan; isPending: boolean; error: Error | null } | undefined,
  // Whether the reader may change it, so the text names the buttons only to those who have them
  operate: boolean,
): { icon: ReactNode; title: string; text: ReactNode } {
  const names = nameList(namesOf(cluster, gateway))
  const waiting = {
    icon: icons.waiting,
    title: 'Waiting for the worker',
    text: "It starts once Velrod's worker picks it up. If it doesn't, make sure velrod worker is running.",
  }
  if (rollback && rollbackStatus === 'queued') return waiting
  if (rollback && rollbackStatus === 'running') {
    return {
      icon: icons.busy,
      title: 'Turning public traffic off',
      text: 'Velrod closes ports 80 and 443 again, then deletes what it put in the cluster for them, and the log shows each step. What someone else put there stays.',
    }
  }
  if (rollback && rollbackStatus === 'failed') {
    return {
      icon: icons.failed,
      title: "Public traffic isn't all turned off",
      text: `${rollback.error ?? noError} The log says why it stopped. Fix that, then turn it off again, which carries on from there.`,
    }
  }
  if (status === 'queued') return waiting
  if (status === 'running') {
    return {
      icon: icons.busy,
      title: gateway.installed ? 'Changing how public traffic comes in' : 'Bringing public traffic in',
      text: gateway.installed
        ? `Visitors keep getting through meanwhile. Once it's done, public traffic comes in through ${names}.`
        : `Velrod makes sure ports 80 and 443 are free on ${names}, then puts what serves them in the cluster. It takes a few minutes, most of them downloading.`,
    }
  }
  if (status === 'failed') {
    return {
      icon: icons.failed,
      title: gateway.installed ? "Velrod couldn't change how public traffic comes in" : "Public traffic isn't in",
      text: `${gateway.run?.error ?? noError} The table says which stage, and the log why. ${operate ? 'Fix that, then try again, or turn it off.' : 'An operator or admin can fix that, then try again.'}`,
    }
  }
  if (gateway.on) {
    return gateway.outdated
      ? {
          icon: icons.outdated,
          title: 'An update is available',
          text: `Public traffic comes in through ${names}, with an Envoy Gateway and cert-manager from an older Velrod. Updating them keeps visitors getting through.`,
        }
      : { icon: icons.on, title: `Comes in through ${names}`, text: 'Envoy serves it on ports 80 and 443, with certificates from cert-manager.' }
  }

  const why = 'Services answer inside the cluster, and at a node\'s address on a port of their own. Turn public traffic on to let visitors in on ports 80 and 443, as a domain needs.'
  if (!operate) return { icon: icons.off, title: 'Off', text: 'Visitors reach nothing on ports 80 and 443. An operator or admin can turn public traffic on.' }
  if (!plan) return { icon: icons.off, title: 'Off', text: `${why} It waits for what else runs on the cluster.` }
  if (plan.isPending) return { icon: icons.busy, title: 'Off', text: `${why} Velrod is reading whether the cluster's nodes can take it.` }
  if (plan.error || !plan.data) {
    const detail = plan.error instanceof ApiError ? (plan.error.problem?.detail ?? plan.error.message) : (plan.error?.message ?? '')
    return { icon: icons.failed, title: "Couldn't read the cluster", text: `${detail} Read again once that's fixed.` }
  }
  if (plan.data.problems.length > 0) {
    return {
      icon: icons.warning,
      title: "The cluster can't take public traffic yet",
      text: (
        <ul className="flex list-disc flex-col gap-1 ps-5">
          {plan.data.problems.map((p) => (
            <li key={p}>{p}</li>
          ))}
        </ul>
      ),
    }
  }
  return { icon: icons.off, title: 'Off', text: why }
}

// The addresses visitors come in at, each to copy, as for a DNS record
function Addresses({ cluster, gateway }: { cluster: Cluster; gateway: Gateway }) {
  const names = new Map(cluster.nodes.map((n) => [n.id, n.name]))
  const all = gateway.nodes.flatMap((n) => n.addresses)
  const hidden = all.every(isPrivateAddress)
  return (
    <section className="flex flex-col gap-1.5">
      <h3 className="font-medium">Addresses for your DNS</h3>
      <ul className="grid grid-cols-[auto_auto_1fr] gap-x-3 gap-y-1">
        {gateway.nodes.flatMap((n) =>
          n.addresses.map((a) => (
            <li key={a} className="col-span-full grid grid-cols-subgrid items-center">
              <span className="text-muted-foreground">{names.get(n.id)}</span>
              <span className="font-mono text-[0.8125rem]">{a}</span>
              <CopyButton text={a} label={`Copy ${a}`} className="justify-self-start" />
            </li>
          )),
        )}
      </ul>
      {hidden ? (
        <p className="text-muted-foreground">
          {all.length === 1 ? "It's a private address" : "They're private addresses"}, so visitors from the internet get through only where a router or
          load balancer forwards ports 80 and 443 to {all.length === 1 ? 'it' : 'them'}.
        </p>
      ) : null}
    </section>
  )
}

const starting: Record<string, { title: (c: string) => string; confirm: string }> = {
  'Turn on': { title: (c) => `Let public traffic into ${c}?`, confirm: 'Turn on' },
  'Try again': { title: (c) => `Try to bring public traffic into ${c} again?`, confirm: 'Try again' },
  Update: { title: (c) => `Update how public traffic comes into ${c}?`, confirm: 'Update' },
  'Change nodes': { title: (c) => `Change the nodes public traffic comes into ${c} through?`, confirm: 'Change nodes' },
}

// The button that brings public traffic in, or changes that, and the dialog that asks which nodes it comes in through
function PickNodes({ cluster, gateway, plan, label, onStarted }: { cluster: Cluster; gateway: Gateway; plan: GatewayPlan; label: string; onStarted: () => void }) {
  const queryClient = useQueryClient()
  const start = useStartGateway()
  const formRef = useRef<HTMLFormElement>(null)
  const id = useId()
  const suggested = () => new Set(plan.nodes.filter((n) => n.suggested).map((n) => n.id))
  const [picked, setPicked] = useState(suggested)
  const able = plan.nodes.filter((n) => !n.problem)
  const { title, confirm } = starting[label]

  return (
    <Operate>
      <ConfirmDialog
        label={label}
        variant={label === 'Turn on' || label === 'Update' ? 'default' : 'outline'}
        title={title(cluster.name)}
        intro={
          gateway.installed
            ? 'Visitors keep getting through while it changes.'
            : "Visitors reach the nodes you pick at the nodes' own addresses, on ports 80 and 443. No load balancer or spare address is needed."
        }
        confirm={confirm}
        errorTitle="It didn't start."
        onOpen={() => setPicked(suggested())}
        onConfirm={() =>
          validForm(formRef.current) &&
          start.mutateAsync({ clusterId: cluster.id, data: { nodeIds: [...picked] } }, {
            // What the nodes run, or what runs on them, moved on since the page read it
            onError: (err) => void (err instanceof ApiError && err.status === 409 && queryClient.invalidateQueries({ queryKey: gatewayQuery(cluster.id).queryKey })),
          })
        }
        onDone={(res) => {
          onStarted()
          queryClient.setQueryData(gatewayQuery(cluster.id).queryKey, successData(res))
        }}
      >
        <form ref={formRef} onSubmit={(e) => e.preventDefault()} className="flex flex-col gap-4">
          <fieldset className="group/nodes flex flex-col gap-2">
            <legend className="mb-2 font-medium">Nodes it comes in through</legend>
            {plan.nodes.map((n) => (
              <NodeChoice
                key={n.id}
                node={n}
                checked={picked.has(n.id)}
                // One of them is enough, so each is wrong only while none is picked
                error={picked.size === 0 ? nonePicked : ''}
                onChange={(on) => setPicked((p) => new Set(on ? [...p, n.id] : [...p].filter((other) => other !== n.id)))}
              />
            ))}
            <FieldErrorText id={`${id}-error`} className="group-has-[:user-invalid]/nodes:flex">
              {nonePicked}
            </FieldErrorText>
          </fieldset>
          {picked.size === 1 && able.length > 1 ? (
            <p className="flex items-start gap-1.5">
              <TriangleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-warning" />
              <span>With one node, visitors can't get through while it's down. Pick two or more, and point your DNS at each.</span>
            </p>
          ) : null}
          {plan.notes.map((note) => (
            <p key={note}>{note}</p>
          ))}
          <section className="flex flex-col gap-1">
            <h2 className="font-medium">What it does</h2>
            <ul className="flex list-disc flex-col gap-1 ps-5">
              <li>Makes sure nothing else answers on ports 80 and 443 of the nodes.</li>
              {gateway.installed && !gateway.outdated ? (
                <>
                  <li>Runs one Envoy on each node you pick and checks that it answers, then stops those on nodes you leave out.</li>
                  <li>
                    Visitors your DNS still sends to a node you leave out can't get through, so take its address out of your DNS first.
                  </li>
                </>
              ) : (
                <>
                  <li>
                    {gateway.installed ? 'Updates what it put in the cluster to ' : 'Puts '}
                    {nameList(plan.installs.map((i) => `${i.name} ${i.version}`))}
                    {gateway.installed ? null : (
                      <>
                        {' '}
                        in the cluster, in the namespace <span className="font-mono text-[0.8125rem]">velrod-system</span>
                      </>
                    )}
                    .
                  </li>
                  <li>Runs one Envoy on each node you pick, and checks that it answers.</li>
                </>
              )}
              {gateway.installed ? null : (
                <li>
                  Makes the cluster a Let's Encrypt account for its certificates, which means you accept{' '}
                  <a href="https://letsencrypt.org/repository/" target="_blank" rel="noreferrer" className={cn(focusRing, 'rounded-sm underline underline-offset-4')}>
                    Let's Encrypt's Subscriber Agreement
                    <span className="sr-only"> (opens in a new tab)</span>
                  </a>
                  .
                </li>
              )}
            </ul>
          </section>
        </form>
      </ConfirmDialog>
    </Operate>
  )
}

const nonePicked = 'Pick at least one node'

// A node to pick, with its addresses, or why it can't be. The whole card picks it.
function NodeChoice({ node, checked, error, onChange }: { node: GatewayPlanNode; checked: boolean; error: string; onChange: (on: boolean) => void }) {
  const id = useId()
  const off = !!node.problem
  return (
    <label
      className={cn(
        'flex items-start gap-3 rounded-lg border p-3 pointer-coarse:p-4',
        off ? 'text-muted-foreground' : 'cursor-pointer transition-colors hover:bg-muted/50 has-checked:border-foreground/40 has-checked:bg-muted/60 has-focus-visible:border-ring has-focus-visible:ring-3 has-focus-visible:ring-ring has-[:user-invalid]:border-destructive',
      )}
    >
      <span className="relative mt-0.5 flex size-4 shrink-0">
        <input
          // Its own rule rather than required, whose message in the browser's bubble would ask for this very box
          ref={(el) => el?.setCustomValidity(off ? '' : error)}
          type="checkbox"
          name="node"
          value={node.id}
          checked={checked && !off}
          disabled={off}
          onChange={(e) => onChange(e.currentTarget.checked)}
          aria-labelledby={`${id}-name`}
          aria-describedby={`${id}-about`}
          className="peer size-4 appearance-none rounded-[4px] border border-input bg-background outline-none checked:border-primary checked:bg-primary focus-visible:outline-hidden disabled:opacity-50 dark:bg-input/30 dark:checked:bg-primary forced-colors:appearance-auto"
        />
        <CheckIcon aria-hidden="true" strokeWidth={3} className="pointer-events-none absolute inset-0 m-auto hidden size-3 text-primary-foreground peer-checked:block forced-colors:hidden" />
      </span>
      <span className="flex min-w-0 flex-col gap-1">
        <span id={`${id}-name`} className="leading-5 font-medium">
          {node.name}
        </span>
        <span id={`${id}-about`} className="text-muted-foreground">
          {node.problem ?? (
            <>
              {node.role === 'control-plane' ? 'The control plane, at ' : 'At '}
              {nameList(node.addresses)}
            </>
          )}
        </span>
      </span>
    </label>
  )
}

// The button that takes public traffic out again, and the dialog that says what goes with it
function TurnOff({ cluster, again, onStarted }: { cluster: Cluster; again: boolean; onStarted: () => void }) {
  const queryClient = useQueryClient()
  const start = useStartGatewayRollback()
  return (
    <Operate>
      <ConfirmDialog
        label={again ? 'Turn off again' : 'Turn off'}
        title={`Turn public traffic off for ${cluster.name}?`}
        intro="Visitors stop reaching the cluster at once on ports 80 and 443. Its services keep running."
        confirm="Turn off"
        destructive
        errorTitle="It didn't start."
        onConfirm={() =>
          start.mutateAsync({ clusterId: cluster.id }, {
            onError: (err) => void (err instanceof ApiError && err.status === 409 && queryClient.invalidateQueries({ queryKey: gatewayQuery(cluster.id).queryKey })),
          })
        }
        onDone={(res) => {
          onStarted()
          queryClient.setQueryData(latestRollbackQuery(cluster.id).queryKey, successData(res))
        }}
      >
        <ul className="flex list-disc flex-col gap-1 ps-5">
          <li>Deletes Envoy Gateway, cert-manager and the Gateway API where Velrod put them there, with every certificate they got.</li>
          <li>Leaves what someone else put there, and anything of Velrod's that something else in the cluster uses by now.</li>
        </ul>
      </ConfirmDialog>
    </Operate>
  )
}
