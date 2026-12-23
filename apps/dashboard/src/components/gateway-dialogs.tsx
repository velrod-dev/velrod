import { useQueryClient } from '@tanstack/react-query'
import { TriangleAlertIcon } from 'lucide-react'
import { useId, useRef, useState } from 'react'
import { useChangeGateway, type Cluster, type Gateway, type GatewayPlan, type GatewayPlanNode } from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'
import { choiceCard } from '@/components/choice-group'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { Checkbox, FieldErrorText } from '@/components/form-field'
import { Operate } from '@/components/operate'
import { useFieldValidity } from '@/hooks/use-field-validity'
import { plural } from '@/lib/clusters'
import { nameList } from '@/lib/format'
import { validForm } from '@/lib/forms'
import { gatewayQuery } from '@/lib/gateway'
import { focusRing, textLink } from '@/lib/styles'

// Changes the nodes public traffic comes into the cluster through, none turning it off, as a dialog's onConfirm and
// onDone do
function useChange(cluster: Cluster, onStarted: () => void) {
  const queryClient = useQueryClient()
  const { mutateAsync } = useChangeGateway()
  const { queryKey } = gatewayQuery(cluster.id)
  return {
    change: (nodeIds: string[]) =>
      mutateAsync({ clusterId: cluster.id, data: { nodeIds } }, {
        // What the nodes run, or what runs on them, moved on since the page read it
        onError: (err) => void (err instanceof ApiError && err.status === 409 && queryClient.invalidateQueries({ queryKey })),
      }),
    onDone: (res: Awaited<ReturnType<typeof mutateAsync>>) => {
      onStarted()
      queryClient.setQueryData(queryKey, successData(res))
    },
  }
}

// What picking the nodes would do now: the button's label, and the dialog's question
function startOf(cluster: Cluster, gateway: Gateway, failed: boolean) {
  if (gateway.nodes.length === 0) return { label: 'Turn on', title: `Let public traffic into ${cluster.name}?` }
  if (failed) return { label: 'Try again', title: `Try to bring public traffic into ${cluster.name} again?` }
  if (gateway.outdated) return { label: 'Update', title: `Update how public traffic comes into ${cluster.name}?` }
  return { label: 'Change nodes', title: `Change the nodes public traffic comes into ${cluster.name} through?` }
}

// The button that brings public traffic in, or changes that, and the dialog that asks which nodes it comes in through.
// Once something in the cluster stands in the way, there's no button, but a dialog that's open stays to say so.
export function PickNodes({
  cluster,
  gateway,
  plan,
  failed,
  reading,
  onOpen,
  onStarted,
  onGone,
}: {
  cluster: Cluster
  gateway: Gateway
  plan: GatewayPlan
  // Whether the last run did
  failed: boolean
  // Whether the plan is being read again, as onOpen asks for, since a node may have joined or recovered since
  reading: boolean
  onOpen: () => void
  onStarted: () => void
  // The dialog closed with its button gone, so focus needs somewhere to go
  onGone: () => void
}) {
  const { change, onDone } = useChange(cluster, onStarted)
  const formRef = useRef<HTMLFormElement>(null)
  const announcerRef = useRef<HTMLDivElement>(null)
  useFieldValidity(formRef, announcerRef)
  const id = useId()
  const suggested = () => new Set(plan.nodes.filter((n) => n.suggested).map((n) => n.id))
  const [ticked, setTicked] = useState(suggested)
  // A plan read again since may have found one can't be
  const able = plan.nodes.filter((n) => !n.problem)
  const picked = able.filter((n) => ticked.has(n.id))
  const blocked = plan.problems.length > 0
  const { label, title } = startOf(cluster, gateway, failed)

  return (
    <Operate>
      <ConfirmDialog
        label={blocked ? undefined : label}
        title={title}
        intro={
          gateway.installed
            ? 'Visitors keep getting through while it changes.'
            : "Visitors reach the nodes you pick at the nodes' own addresses, on ports 80 and 443. No load balancer or spare address is needed."
        }
        confirm={label}
        errorTitle="It didn't start."
        onOpen={() => {
          setTicked(suggested())
          onOpen()
        }}
        onConfirm={() => {
          if (!validForm(formRef.current)) return undefined
          // With no node able to be picked the form asks for none, and none would turn public traffic off
          if (picked.length === 0) return Promise.reject(new Error(plan.problems.join(' ')))
          return change(picked.map((n) => n.id))
        }}
        onDone={onDone}
        onClose={blocked ? onGone : undefined}
      >
        {/* With no box to focus, the form is, so the dialog still scrolls from the keyboard */}
        <form
          ref={formRef}
          aria-label={title}
          tabIndex={able.length > 0 ? undefined : 0}
          onSubmit={(e) => e.preventDefault()}
          className={`flex flex-col gap-4 rounded-sm ${focusRing}`}
        >
          {/* First, so nobody agrees to it without having seen it */}
          {gateway.installed ? null : (
            <p>
              Velrod makes the cluster a Let's Encrypt account for its certificates, which means you accept{' '}
              <a href="https://letsencrypt.org/repository/" target="_blank" rel="noreferrer" className={textLink(true)}>
                Let's Encrypt's Subscriber Agreement
                <span className="sr-only"> (opens in a new tab)</span>
              </a>
              .
            </p>
          )}
          <div>
            <fieldset className="group/nodes flex flex-col gap-2">
              <legend className="mb-2 font-medium">
                Nodes it comes in through
                {reading ? <span className="font-normal text-muted-foreground"> Reading them again…</span> : null}
              </legend>
              {plan.nodes.map((n) => (
                <NodeChoice
                  key={n.id}
                  node={n}
                  checked={ticked.has(n.id)}
                  // One of them is enough, so each is wrong only while none is picked
                  error={picked.length === 0 ? nonePicked : ''}
                  errorId={`${id}-error`}
                  onChange={(on) => setTicked((t) => new Set(on ? [...t, n.id] : [...t].filter((other) => other !== n.id)))}
                />
              ))}
              <FieldErrorText id={`${id}-error`} className="group-has-[:user-invalid]/nodes:flex">
                {nonePicked}
              </FieldErrorText>
            </fieldset>
            {/* Said as it appears, for whoever unticks the second */}
            <div role="status">
              {picked.length === 1 && able.length > 1 ? (
                <p className="mt-4 flex items-start gap-1.5">
                  <TriangleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-warning" />
                  <span>With one node, visitors can't get through while it's down. Pick two or more, and point your DNS at each.</span>
                </p>
              ) : null}
            </div>
          </div>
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
            </ul>
          </section>
          <div ref={announcerRef} aria-live="polite" className="sr-only" />
        </form>
      </ConfirmDialog>
    </Operate>
  )
}

const nonePicked = 'Pick at least one node'

// A node to pick, with its addresses, or why it can't be. The whole card picks it.
function NodeChoice({
  node,
  checked,
  error,
  errorId,
  onChange,
}: {
  node: GatewayPlanNode
  checked: boolean
  error: string
  // The element that shows the error
  errorId: string
  onChange: (on: boolean) => void
}) {
  const id = useId()
  const off = !!node.problem
  // None when Velrod couldn't read them
  const at = nameList(node.addresses)
  return (
    <label className={off ? 'flex items-start gap-3 rounded-lg border p-3 text-muted-foreground pointer-coarse:p-4' : choiceCard}>
      <span className="mt-0.5 flex">
        <Checkbox
          // Its own rule rather than required, whose message in the browser's bubble would ask for this very box
          ref={(el) => el?.setCustomValidity(off ? '' : error)}
          name="node"
          value={node.id}
          checked={checked && !off}
          disabled={off}
          onChange={(e) => onChange(e.currentTarget.checked)}
          aria-labelledby={`${id}-name`}
          aria-describedby={`${id}-about`}
          data-error={errorId}
          data-rule={error}
          // The card draws the ring
          className="focus-visible:ring-0"
        />
      </span>
      <span className="flex min-w-0 flex-col gap-1">
        <span id={`${id}-name`} className="leading-5 font-medium">
          {node.name}
        </span>
        <span id={`${id}-about`} className="text-muted-foreground">
          {node.problem ?? (node.role === 'control-plane' ? `The control plane${at && `, at ${at}`}` : at && `At ${at}`)}
        </span>
      </span>
    </label>
  )
}

// The button that takes public traffic out again, and the dialog that says what goes with it
export function TurnOff({
  cluster,
  domains,
  again,
  onStarted,
}: {
  cluster: Cluster
  // How many its services have, which stop working
  domains: number
  again: boolean
  onStarted: () => void
}) {
  const { change, onDone } = useChange(cluster, onStarted)
  return (
    <Operate>
      <ConfirmDialog
        label={again ? 'Turn off again' : 'Turn off'}
        title={`Turn public traffic off for ${cluster.name}?`}
        intro="Visitors stop reaching the cluster at once on ports 80 and 443. Its services keep running."
        confirm="Turn off"
        destructive
        errorTitle="It didn't start."
        onConfirm={() => change([])}
        onDone={onDone}
      >
        <ul className="flex list-disc flex-col gap-1 ps-5">
          {domains > 0 ? (
            <li>
              {plural(domains, 'domain stops', 'domains stop')} working. Velrod keeps {domains === 1 ? 'it' : 'them'}, and gets new certificates once public
              traffic is back on.
            </li>
          ) : null}
          <li>Deletes Envoy Gateway, cert-manager and the Gateway API where Velrod put them there, with every certificate they got.</li>
          <li>Leaves what someone else put there, and anything of Velrod's that something else in the cluster uses by now.</li>
        </ul>
      </ConfirmDialog>
    </Operate>
  )
}
