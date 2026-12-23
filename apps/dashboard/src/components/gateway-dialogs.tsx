import { useQueryClient } from '@tanstack/react-query'
import { TriangleAlertIcon } from 'lucide-react'
import { useId, useRef, useState } from 'react'
import { useChangeGateway, type Cluster, type Gateway, type GatewayPlan, type GatewayPlanNode } from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'
import { choiceCard } from '@/components/choice-group'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { Checkbox, FieldErrorText } from '@/components/form-field'
import { Operate } from '@/components/operate'
import { nameList } from '@/lib/format'
import { validForm } from '@/lib/forms'
import { gatewayQuery } from '@/lib/gateway'
import { textLink } from '@/lib/styles'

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

// What picking the nodes would do now: the button, and the dialog's question
function startOf(cluster: Cluster, gateway: Gateway, failed: boolean) {
  if (gateway.nodes.length === 0) return { label: 'Turn on', variant: 'default', title: `Let public traffic into ${cluster.name}?` } as const
  if (failed) return { label: 'Try again', variant: 'outline', title: `Try to bring public traffic into ${cluster.name} again?` } as const
  if (gateway.outdated) return { label: 'Update', variant: 'default', title: `Update how public traffic comes into ${cluster.name}?` } as const
  return { label: 'Change nodes', variant: 'outline', title: `Change the nodes public traffic comes into ${cluster.name} through?` } as const
}

// The button that brings public traffic in, or changes that, and the dialog that asks which nodes it comes in through
export function PickNodes({
  cluster,
  gateway,
  plan,
  failed,
  onStarted,
}: {
  cluster: Cluster
  gateway: Gateway
  plan: GatewayPlan
  // Whether the last run did
  failed: boolean
  onStarted: () => void
}) {
  const { change, onDone } = useChange(cluster, onStarted)
  const formRef = useRef<HTMLFormElement>(null)
  const id = useId()
  const suggested = () => new Set(plan.nodes.filter((n) => n.suggested).map((n) => n.id))
  const [picked, setPicked] = useState(suggested)
  const able = plan.nodes.filter((n) => !n.problem)
  const { label, variant, title } = startOf(cluster, gateway, failed)

  return (
    <Operate>
      <ConfirmDialog
        label={label}
        variant={variant}
        title={title}
        intro={
          gateway.installed
            ? 'Visitors keep getting through while it changes.'
            : "Visitors reach the nodes you pick at the nodes' own addresses, on ports 80 and 443. No load balancer or spare address is needed."
        }
        confirm={label}
        errorTitle="It didn't start."
        onOpen={() => setPicked(suggested())}
        onConfirm={() => validForm(formRef.current) && change([...picked])}
        onDone={onDone}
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
                  <a href="https://letsencrypt.org/repository/" target="_blank" rel="noreferrer" className={textLink(true)}>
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
          // The card draws the ring
          className="focus-visible:ring-0"
        />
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
export function TurnOff({ cluster, again, onStarted }: { cluster: Cluster; again: boolean; onStarted: () => void }) {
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
          <li>Deletes Envoy Gateway, cert-manager and the Gateway API where Velrod put them there, with every certificate they got.</li>
          <li>Leaves what someone else put there, and anything of Velrod's that something else in the cluster uses by now.</li>
        </ul>
      </ConfirmDialog>
    </Operate>
  )
}
