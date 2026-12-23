import { useQuery } from '@tanstack/react-query'
import { CircleCheckIcon, CircleFadingArrowUpIcon, CircleXIcon, ClockIcon, GlobeIcon, LoaderCircleIcon, TriangleAlertIcon } from 'lucide-react'
import { useEffect, useRef, type ReactNode } from 'react'
import type { Cluster, Gateway, GatewayPlan } from '@/api/api.gen'
import { ApiError } from '@/api/fetch'
import { Announcement } from '@/components/announcement'
import { BaseDomain } from '@/components/base-domain'
import { CopyButton } from '@/components/copy-button'
import { PickNodes, TurnOff } from '@/components/gateway-dialogs'
import { RequestedBy } from '@/components/requested-by'
import { Authority } from '@/components/service-domains'
import { StageTable } from '@/components/setup-status'
import { StatusRow } from '@/components/status-row'
import { Button } from '@/components/ui/button'
import { useAllowed } from '@/hooks/use-allowed'
import { displayStatus, type RunStatus } from '@/hooks/use-run-log'
import { duration, finishedFormat, nameList } from '@/lib/format'
import { isPrivateAddress } from '@/lib/addresses'
import { gatewayPlanQuery } from '@/lib/gateway'
import { noError } from '@/lib/states'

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
 * The Public traffic row: whether visitors reach the cluster, and at which addresses, with the run that brings it in,
 * changes its nodes or takes it out. Each starts once a dialog that says what it does is confirmed.
 */
export function GatewayStatus({
  cluster,
  gateway,
  logStatus,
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
  // Nothing else of the cluster's waits or runs, so a run could start
  idle: boolean
  // Moves focus to the row each time it changes, as useStarted counts
  focus: number
  onStarted: () => void
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  const on = gateway.nodes.length > 0
  const status = gateway.run ? displayStatus(gateway.run.status, logStatus) : undefined
  // Once it's off, the run that turned it off has nothing left to say
  const run = on || status !== 'done' ? gateway.run : undefined
  const summaryRef = useRef<HTMLElement>(null)
  const operate = useAllowed('operate')
  useEffect(() => {
    if (focus) summaryRef.current?.focus()
  }, [focus])
  // Read only for those it could lead to something for; turning it off that failed is finished first
  const planned = idle && operate && (on || status !== 'failed')
  const plan = useQuery({ ...gatewayPlanQuery(cluster), enabled: planned })

  const trouble = planned ? planTrouble(plan) : undefined
  const { icon, title, text } = rowState(cluster, gateway, status, planned ? plan : undefined, trouble, operate)
  const finished = run && (status === 'done' || status === 'failed') && run.startedAt && run.finishedAt ? { from: run.startedAt, to: run.finishedAt } : null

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
            {idle && (on || status === 'failed') ? <TurnOff cluster={cluster} domains={gateway.domains} again={!on} onStarted={onStarted} /> : null}
            {planned && plan.data ? (
              <PickNodes
                cluster={cluster}
                gateway={gateway}
                plan={plan.data}
                failed={status === 'failed'}
                reading={plan.isFetching}
                onOpen={() => void plan.refetch()}
                onStarted={onStarted}
                onGone={() => summaryRef.current?.focus()}
              />
            ) : null}
            {planned && (plan.isPending || trouble) ? (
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
            <RequestedBy run={run} />
          </div>
          {/* Off, the row's own text says it */}
          {on && trouble ? (
            <section className="flex flex-col gap-1">
              <h3 className="font-medium">Why its nodes can't be changed now</h3>
              {trouble}
            </section>
          ) : null}
          {/* After a change that failed, not every node picked may answer */}
          {gateway.installed && status === 'done' ? <Addresses cluster={cluster} gateway={gateway} /> : null}
          {on && gateway.installed ? <BaseDomain cluster={cluster} gateway={gateway} /> : null}
          {on && gateway.baseDomain?.certificate === 'private' && gateway.authority ? (
            <Authority clusterName={cluster.name} certificate={gateway.authority} />
          ) : null}
          {run ? <StageTable run={run} nodes={cluster.nodes} undoing={false} linkNodes first="ports" caption="Each node's stages" /> : null}
        </div>
      </StatusRow>
      {gateway.run && status ? <Announcement message={runMessage(on, status, title, gateway.run.error)} /> : null}
    </>
  )
}

// What a screen reader hears as a run moves on, in the row's own words
function runMessage(on: boolean, status: RunStatus, title: string, error = '') {
  if (status === 'queued') return `Waiting for Velrod's worker to ${on ? 'bring public traffic in' : 'turn public traffic off'}.`
  if (status === 'running') return `${title}.`
  if (status === 'failed') return `${title}. ${error}`
  return on ? 'Finished: the cluster takes public traffic.' : 'Public traffic is off: no visitors reach the cluster on ports 80 and 443.'
}

// What keeps the nodes from being picked now, by the plan Velrod read, or nothing
function planTrouble(plan: { data?: GatewayPlan; error: Error | null }) {
  if (plan.error) {
    const detail = plan.error instanceof ApiError ? (plan.error.problem?.detail ?? plan.error.message) : plan.error.message
    return <p>Velrod couldn't read the cluster. {detail} Read again once that's fixed.</p>
  }
  if (!plan.data?.problems.length) return undefined
  return (
    <ul className="flex list-disc flex-col gap-1 ps-5">
      {plan.data.problems.map((p) => (
        <li key={p}>{p}</li>
      ))}
    </ul>
  )
}

// Where the row is: a run, then what's there, or could be
function rowState(
  cluster: Cluster,
  gateway: Gateway,
  status: RunStatus | undefined,
  plan: { isPending: boolean; error: Error | null } | undefined,
  // What planTrouble says of it
  trouble: ReactNode,
  // Whether the reader may change it, so the text names the buttons only to those who have them
  operate: boolean,
): { icon: ReactNode; title: string; text: ReactNode } {
  const on = gateway.nodes.length > 0
  const byId = nodeNames(cluster)
  const names = nameList(gateway.nodes.map((n) => byId.get(n.id) ?? 'node'))
  const error = gateway.run?.error ?? noError
  if (status === 'queued') {
    return {
      icon: icons.waiting,
      title: 'Waiting for the worker',
      text: "It starts once Velrod's worker picks it up. If it doesn't, make sure velrod worker is running.",
    }
  }
  if (status === 'running' && !on) {
    return {
      icon: icons.busy,
      title: 'Turning public traffic off',
      text: 'Velrod closes ports 80 and 443 again, then deletes what it put in the cluster for them, and the log shows each step. What someone else put there stays.',
    }
  }
  if (status === 'running') {
    return {
      icon: icons.busy,
      title: gateway.installed ? 'Changing how public traffic comes in' : 'Bringing public traffic in',
      text: gateway.installed
        ? `Visitors keep getting through meanwhile. Once it's done, public traffic comes in through ${names}.`
        : `Velrod makes sure ports 80 and 443 are free on ${names}, then puts what serves them in the cluster. It takes a few minutes, most of them downloading.`,
    }
  }
  if (status === 'failed' && !on) {
    return {
      icon: icons.failed,
      title: "Public traffic isn't all turned off",
      text: `${error} The table says why. ${operate ? 'Fix that, then turn it off again, which carries on from there.' : 'An operator or admin can fix that, then turn it off again.'}`,
    }
  }
  if (status === 'failed') {
    return {
      icon: icons.failed,
      title: gateway.installed ? "Velrod couldn't change how public traffic comes in" : "Public traffic isn't in",
      text: `${error} The table says which stage, and why. ${operate ? 'Fix that, then try again, or turn it off.' : 'An operator or admin can fix that, then try again.'}`,
    }
  }
  if (on) {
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
  if (trouble) {
    return plan.error
      ? { icon: icons.failed, title: "Couldn't read the cluster", text: trouble }
      : { icon: icons.warning, title: "The cluster can't take public traffic yet", text: trouble }
  }
  return { icon: icons.off, title: 'Off', text: why }
}

const nodeNames = (cluster: Cluster) => new Map(cluster.nodes.map((n) => [n.id, n.name]))

// The addresses visitors come in at, each to copy, as for a DNS record
function Addresses({ cluster, gateway }: { cluster: Cluster; gateway: Gateway }) {
  const names = nodeNames(cluster)
  const all = gateway.nodes.flatMap((n) => n.addresses)
  // None once it's turned off, or before a run has read them
  if (all.length === 0) return null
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
