import { useQueryClient } from '@tanstack/react-query'
import { Link, createFileRoute, useNavigate } from '@tanstack/react-router'
import { CheckIcon, InfoIcon, PlusIcon, TriangleAlertIcon, XIcon } from 'lucide-react'
import { Fragment, useRef, useState, type FormEvent, type ReactNode, type RefObject } from 'react'
import { flushSync } from 'react-dom'
import {
  ContainerRuntime,
  KubernetesVersion,
  getGetSSHKeySuspenseQueryOptions,
  getListClustersQueryKey,
  getListNodesQueryKey,
  useCreateCluster,
  type Cni,
  type NewCluster,
} from '@/api/api.gen'
import { ChoiceGroup, type Choice } from '@/components/choice-group'
import { FormErrors, TextField } from '@/components/form-field'
import { LoadError } from '@/components/load-error'
import { NodeFields } from '@/components/node-fields'
import { SSHKeySection } from '@/components/ssh-key-section'
import { Button, buttonVariants } from '@/components/ui/button'
import { FieldGroup } from '@/components/ui/field'
import { Label } from '@/components/ui/label'
import { useFieldValidity } from '@/hooks/use-field-validity'
import { useServerErrors } from '@/hooks/use-server-errors'
import { identifierInput, nodeFieldLabels } from '@/lib/forms'
import { MAIN_CONTENT_ID } from '@/lib/landmarks'
import { cn } from '@/lib/utils'

export const Route = createFileRoute('/clusters/new')({
  staticData: { title: 'Create cluster' },
  head: () => ({ meta: [{ title: 'Create cluster | Velrod' }] }),
  // The key is created once when the API first starts, so it never goes stale
  loader: ({ context }) =>
    context.queryClient.query({ ...getGetSSHKeySuspenseQueryOptions(), staleTime: 'static' }),
  errorComponent: ({ error }) => <LoadError title="Couldn't load Velrod's SSH key." error={error} />,
  component: NewClusterPage,
})

const steps = [
  { id: 'cluster', title: 'Cluster' },
  { id: 'network', title: 'Network' },
  { id: 'control-plane', title: 'Control plane' },
  { id: 'workers', title: 'Workers' },
  { id: 'review', title: 'Review' },
] as const

const controlPlaneStep = 2
const workersStep = 3
const reviewStep = steps.length - 1

// The control plane is the first node in the request, and the workers follow it
const controlPlane = 'nodes[0].'
const workerPrefix = (index: number) => `nodes[${index + 1}].`

type Worker = { key: number; defaults: { name: string; sshPort: string } }

// Each message from the API continues its field's name
const labels: Record<string, string> = {
  name: 'Cluster name',
  kubernetesVersion: 'Kubernetes version',
  containerRuntime: 'Container runtime',
  cni: 'Pod network add-on',
  scheduleOnControlPlane: 'Workloads on the control plane',
  podNetworkCidr: 'Pod network',
  serviceCidr: 'Service network',
  dnsDomain: 'DNS domain',
  controlPlaneEndpoint: 'Control plane endpoint',
  nodes: 'Nodes',
  ...nodeFieldLabels(controlPlane),
}

const minor = (version: KubernetesVersion) => Number(version.split('.')[1])

// Newest first; the generated object's keys look like integers, so JavaScript lists them oldest first
const versionChoices: Choice<KubernetesVersion>[] = Object.values(KubernetesVersion)
  .toSorted((a, b) => minor(b) - minor(a))
  .map((version, i) => ({ value: version, label: version, description: i === 0 ? 'Newest' : undefined }))

const runtimeChoices: Choice<ContainerRuntime>[] = [
  { value: ContainerRuntime.containerd, label: 'containerd', description: 'The runtime most Kubernetes clusters use.' },
  {
    value: ContainerRuntime['cri-o'],
    label: 'CRI-O',
    description: 'A lightweight runtime made only for Kubernetes, released alongside each Kubernetes version.',
  },
]

const cniChoices: Choice<Cni>[] = [
  {
    value: 'flannel',
    label: 'Flannel',
    description: "A simple overlay network. It doesn't enforce NetworkPolicies. Nodes must allow UDP 8472 between them.",
  },
  {
    value: 'cilium',
    label: 'Cilium',
    description:
      'eBPF-based networking that enforces NetworkPolicies. Needs Linux 5.10 or newer, and UDP 8472 and TCP 4240 open between nodes.',
  },
]

const octet = '(25[0-5]|2[0-4][0-9]|1[0-9]{2}|[1-9]?[0-9])'
const cidrPattern = `(${octet}\\.){3}${octet}/(3[0-2]|[12]?[0-9])`


const runtimeLabels = Object.fromEntries(runtimeChoices.map((c) => [c.value, c.label])) as Record<
  ContainerRuntime,
  string
>
const cniLabels = Object.fromEntries(cniChoices.map((c) => [c.value, c.label])) as Record<Cni, string>

function NewClusterPage() {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const createCluster = useCreateCluster()
  const rootRef = useRef<HTMLDivElement>(null)
  const announcerRef = useRef<HTMLDivElement>(null)
  const addWorkerRef = useRef<HTMLButtonElement>(null)
  const forms = useRef<(HTMLFormElement | null)[]>([])
  const headings = useRef<(HTMLHeadingElement | null)[]>([])
  const nextWorkerKey = useRef(0)
  const [workers, setWorkers] = useState<Worker[]>([])
  useFieldValidity(rootRef, announcerRef)
  const serverErrors = useServerErrors({
    ...labels,
    ...Object.assign({}, ...workers.map((_, i) => nodeFieldLabels(workerPrefix(i)))),
  })
  const [formErrors, setFormErrors] = useState<string[]>([])
  const [current, setCurrent] = useState(0)
  // The furthest step reached, so the progress list can go back to any step up to it
  const [reached, setReached] = useState(0)
  const [draft, setDraft] = useState<NewCluster>()

  // Every step's values; hidden steps stay mounted, so nothing typed is lost
  const formValues = () => {
    const values = new Map<string, string>()
    for (const form of forms.current) {
      if (form) for (const [key, value] of new FormData(form)) values.set(key, String(value))
    }
    return values
  }

  const collect = (): NewCluster => {
    const values = formValues()
    const text = (name: string) => values.get(name) ?? ''
    // Optional fields left empty are left out, not sent as empty strings
    const optional = (name: string) => text(name).trim() || undefined
    return {
      name: text('name'),
      kubernetesVersion: text('kubernetesVersion') as KubernetesVersion,
      containerRuntime: text('containerRuntime') as ContainerRuntime,
      cni: text('cni') as Cni,
      podNetworkCidr: text('podNetworkCidr'),
      serviceCidr: text('serviceCidr'),
      dnsDomain: text('dnsDomain'),
      controlPlaneEndpoint: optional('controlPlaneEndpoint'),
      scheduleOnControlPlane: values.has('scheduleOnControlPlane'),
      nodes: [
        {
          role: 'control-plane',
          name: text(`${controlPlane}name`),
          address: text(`${controlPlane}address`),
          sshPort: Number(text(`${controlPlane}sshPort`)),
          sshUser: text(`${controlPlane}sshUser`),
          internalIp: optional(`${controlPlane}internalIp`),
        },
        ...workers.map((_, i) => ({
          role: 'worker' as const,
          name: text(`${workerPrefix(i)}name`),
          address: text(`${workerPrefix(i)}address`),
          sshPort: Number(text(`${workerPrefix(i)}sshPort`)),
          sshUser: text(`${workerPrefix(i)}sshUser`),
          internalIp: optional(`${workerPrefix(i)}internalIp`),
        })),
      ],
    }
  }

  // One polite announcement, a moment after focus has moved, so the two don't talk over each other
  const announce = (message: string) => {
    const announcer = announcerRef.current
    if (!announcer) return
    announcer.textContent = ''
    setTimeout(() => {
      announcer.textContent = message
    }, 500)
  }

  // A new worker takes the next free worker-N name and the SSH port of the node before it. Its SSH user starts
  // empty: each server can have its own.
  const addWorker = () => {
    const values = formValues()
    const previous = workers.length > 0 ? workerPrefix(workers.length - 1) : controlPlane
    const names = new Set([...values].filter(([key]) => key.endsWith('].name')).map(([, value]) => value))
    let n = workers.length + 1
    while (names.has(`worker-${n}`)) n++
    const key = nextWorkerKey.current++
    const defaults = {
      name: `worker-${n}`,
      sshPort: values.get(`${previous}sshPort`) || '22',
    }
    flushSync(() => setWorkers((list) => [...list, { key, defaults }]))
    // Its name is already filled in, so start at its address
    document.getElementById(`worker-${key}-address`)?.focus()
  }

  const removeWorker = (index: number) => {
    const removed = workers[index]
    const name = (document.getElementById(`worker-${removed.key}-name`) as HTMLInputElement | null)?.value
    // The workers after it move up an index, so server errors named by index no longer line up
    serverErrors.reset()
    forms.current[workersStep]?.querySelectorAll('input').forEach((input) => input.setCustomValidity(''))
    flushSync(() => setWorkers((list) => list.filter((w) => w.key !== removed.key)))
    // Focus stays where the worker was: on the one that took its place, the one before it, or the add button
    const neighbor = workers[index + 1] ?? workers[index - 1]
    const target = neighbor ? document.getElementById(`worker-${neighbor.key}-heading`) : addWorkerRef.current
    target?.focus()
    announce(`Removed ${name || `worker ${index + 1}`}.`)
  }

  // Its heading takes focus, unless the step opens to show an error, which focuses the field instead
  const show = (index: number, focusHeading = true) => {
    flushSync(() => {
      setCurrent(index)
      setReached((r) => Math.max(r, index))
      // The workers step and the review show what earlier steps chose
      setDraft(collect())
    })
    if (focusHeading) headings.current[index]?.focus()
  }

  // Opens the first step before target that isn't valid, with its errors; false when there is none
  const openFirstInvalid = (target: number) => {
    const invalid = forms.current.slice(0, target).findIndex((form) => form && !form.checkValidity())
    if (invalid === -1) return false
    show(invalid, false)
    // A blocked submit shows every error in the step and focuses the first
    forms.current[invalid]?.requestSubmit()
    return true
  }

  // Back is always open; moving forward needs every step before the target to be valid
  const goTo = (target: number) => {
    if (target > current && openFirstInvalid(target)) return
    show(target)
  }

  const next = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    goTo(current + 1)
  }

  const create = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    setFormErrors([])
    if (openFirstInvalid(reviewStep)) return

    createCluster.mutate(
      { data: collect() },
      {
        onSuccess: async (res) => {
          // Both lists are off screen, so refetch them now rather than show stale ones first
          await Promise.all(
            [getListClustersQueryKey(), getListNodesQueryKey()].map((queryKey) =>
              queryClient.invalidateQueries({ queryKey, refetchType: 'all' }),
            ),
          )
          const created = res.status === 201 ? res.data.name : undefined
          await navigate({ to: '/clusters', search: { created } })
          // The submit button is gone, so start the new page from its title
          document.getElementById(MAIN_CONTENT_ID)?.focus()
        },
        onError: (err) => {
          if (!rootRef.current) return
          // Each rejected field opens on its own step
          const reveal = (control: HTMLElement) => {
            const step = forms.current.findIndex((form) => form?.contains(control))
            if (step !== -1) show(step, false)
          }
          setFormErrors(serverErrors.show(rootRef.current, err, reveal))
        },
      },
    )
  }

  const back = () => show(current - 1)
  const step = (index: number) => ({
    index,
    current,
    formRef: (el: HTMLFormElement | null) => {
      forms.current[index] = el
    },
    headingRef: (el: HTMLHeadingElement | null) => {
      headings.current[index] = el
    },
    onSubmit: index === reviewStep ? create : next,
  })
  const errorProps = { errors: serverErrors.errors, onEdit: serverErrors.clear }

  return (
    <div ref={rootRef} className="mx-auto flex w-full max-w-2xl flex-col gap-6">
      <Stepper current={current} reached={reached} onSelect={goTo} />

      <Step {...step(0)}>
        {/* Read once, before anything is filled in */}
        <KubeadmNotice />
        <TextField
          id="cluster-name"
          name="name"
          label={labels.name}
          hint="Letters, digits, hyphens, underscores and dots, like Production or prod-eu."
          constraintMessage="Use 1 to 63 letters, digits, hyphens, underscores or dots, starting and ending with a letter or digit."
          serverError={serverErrors.errors.name}
          onEdit={serverErrors.clear}
          maxLength={63}
          pattern="[A-Za-z0-9]([A-Za-z0-9._\-]*[A-Za-z0-9])?"
          enterKeyHint="next"
          {...identifierInput}
        />
        <ChoiceGroup
          id="cluster-kubernetesVersion"
          name="kubernetesVersion"
          legend={labels.kubernetesVersion}
          hint="Every node gets the newest patch release of this version from pkgs.k8s.io."
          choices={versionChoices}
          defaultValue={versionChoices[0].value}
          className="grid-cols-3"
        />
        <ChoiceGroup
          id="cluster-containerRuntime"
          name="containerRuntime"
          legend={labels.containerRuntime}
          hint="Every node runs the same one."
          choices={runtimeChoices}
          defaultValue={ContainerRuntime.containerd}
          className="sm:grid-cols-2"
        />
        <StepActions index={0} onBack={back} />
      </Step>

      <Step {...step(1)}>
        <ChoiceGroup
          id="cluster-cni"
          name="cni"
          legend={labels.cni}
          hint="The CNI plugin that connects Pods across nodes."
          choices={cniChoices}
          required
          constraintMessage="Choose a Pod network add-on."
          className="sm:grid-cols-2"
        />
        <NetworkFields {...errorProps} />
        <StepActions index={1} onBack={back} />
      </Step>

      <Step {...step(2)}>
        <SSHKeySection />
        <NodeFields
          idPrefix="control-plane"
          namePrefix={controlPlane}
          nameHint="Its Kubernetes node name: lowercase letters, digits and hyphens, like control-plane-1."
          internalIpHint="The IP address other nodes reach it on, which kubeadm advertises the API server on. Leave it empty to use the address of its default route."
          internalIp
          {...errorProps}
        />
        <CheckboxField
          id="cluster-scheduleOnControlPlane"
          name="scheduleOnControlPlane"
          label="Run workloads on the control plane"
          hint="kubeadm keeps regular Pods off control plane nodes. Allow them for a single-node cluster, or to use the control plane's spare capacity."
        />
        <StepActions index={2} onBack={back} />
      </Step>

      <Step {...step(workersStep)}>
        <WorkersStep
          workers={workers}
          draft={draft}
          addRef={addWorkerRef}
          onAdd={addWorker}
          onRemove={removeWorker}
          onAllowWorkloads={() => {
            // Straight to the setting, rather than the top of the step
            show(controlPlaneStep, false)
            document.getElementById('cluster-scheduleOnControlPlane')?.focus()
          }}
          {...errorProps}
        />
        <StepActions index={workersStep} onBack={back} />
      </Step>

      <Step {...step(reviewStep)}>
        {draft ? <Review draft={draft} onEdit={show} /> : null}
        <FormErrors title="Couldn't create the cluster." errors={formErrors} />
        <p className="text-sm text-muted-foreground">
          For now, Velrod only saves the cluster: it doesn't connect to its nodes yet.
        </p>
        <StepActions index={reviewStep} onBack={back}>
          {/* Disabled only while a valid submission is in flight, to prevent double posts */}
          <Button type="submit" disabled={createCluster.isPending}>
            {createCluster.isPending ? 'Creating cluster…' : 'Create cluster'}
          </Button>
        </StepActions>
      </Step>

      {/* Announces errors that appear when the user leaves a field */}
      <div ref={announcerRef} aria-live="polite" className="sr-only" />
    </div>
  )
}

function KubeadmNotice() {
  return (
    <section
      aria-labelledby="kubeadm-heading"
      className="flex items-start gap-3 rounded-lg border bg-muted/40 p-4 text-sm"
    >
      <InfoIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-muted-foreground" />
      <div className="flex flex-col gap-1">
        <h2 id="kubeadm-heading" className="font-medium">
          Velrod sets up clusters with kubeadm, on apt-based Linux{' '}
          <span className="font-normal text-muted-foreground">(more distributions will be supported)</span>
        </h2>
        <p className="text-muted-foreground">
          Every node needs a distribution that installs packages with apt, such as Debian or Ubuntu, and must reach
          the other nodes over the network. The control plane needs at least 2 CPUs and 2 GB of RAM. Velrod logs in
          over SSH, prepares the system, installs the container runtime and the Kubernetes packages, then runs
          kubeadm init and kubeadm join.
        </p>
      </div>
    </section>
  )
}

// Steps up to the furthest one reached are buttons; the rest can't be skipped to
function Stepper({
  current,
  reached,
  onSelect,
}: {
  current: number
  reached: number
  onSelect: (index: number) => void
}) {
  return (
    <nav aria-label="Progress">
      <ol className="flex items-center gap-3">
        {steps.map((step, i) => {
          const isCurrent = i === current
          const done = i < reached && !isCurrent
          const marker = (
            <>
              <span
                className={cn(
                  'flex size-6 shrink-0 items-center justify-center rounded-full border text-xs tabular-nums',
                  isCurrent
                    ? 'border-foreground bg-foreground text-background'
                    : done
                      ? 'border-foreground/40'
                      : 'text-muted-foreground',
                )}
              >
                {done ? <CheckIcon aria-hidden="true" className="size-3.5" /> : i + 1}
              </span>
              {/* On phones only the current step's name shows; the others stay readable */}
              <span
                className={cn(
                  'text-sm whitespace-nowrap',
                  isCurrent ? 'font-medium' : 'text-muted-foreground max-sm:sr-only',
                )}
              >
                {step.title}
                {done ? <span className="sr-only"> (completed)</span> : null}
              </span>
            </>
          )
          return (
            <li
              key={step.id}
              aria-current={isCurrent ? 'step' : undefined}
              className="flex min-w-0 items-center gap-3 not-last:flex-1"
            >
              {i <= reached && !isCurrent ? (
                <button
                  type="button"
                  onClick={() => onSelect(i)}
                  className="flex items-center gap-2 rounded-md outline-hidden focus-visible:ring-3 focus-visible:ring-ring/50 hover:[&>span:last-child]:text-foreground"
                >
                  {marker}
                </button>
              ) : (
                <span className="flex items-center gap-2">{marker}</span>
              )}
              {i < steps.length - 1 ? <span aria-hidden="true" className="h-px min-w-3 flex-1 bg-border" /> : null}
            </li>
          )
        })}
      </ol>
    </nav>
  )
}

// One step: its own form, so Next validates only its fields. Hidden while inactive, which keeps it out of the tab
// order and the accessibility tree but keeps what was typed.
function Step({
  index,
  current,
  formRef,
  headingRef,
  onSubmit,
  children,
}: {
  index: number
  current: number
  formRef: (el: HTMLFormElement | null) => void
  headingRef: (el: HTMLHeadingElement | null) => void
  onSubmit: (e: FormEvent<HTMLFormElement>) => void
  children: ReactNode
}) {
  const { id, title } = steps[index]
  return (
    <form
      ref={formRef}
      method="post"
      hidden={index !== current}
      aria-labelledby={`step-${id}-heading`}
      onSubmit={onSubmit}
      className="flex flex-col gap-5"
    >
      {/* Shown in the progress list; here for screen readers, to name the form and take focus as the step opens */}
      <h2 ref={headingRef} id={`step-${id}-heading`} tabIndex={-1} className="sr-only">
        {title}
      </h2>
      <FieldGroup className="gap-5">{children}</FieldGroup>
    </form>
  )
}

function StepActions({ index, onBack, children }: { index: number; onBack: () => void; children?: ReactNode }) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-2 border-t pt-5">
      {index === 0 ? (
        <Link to="/clusters" className={buttonVariants({ variant: 'outline' })}>
          Cancel
        </Link>
      ) : (
        <Button type="button" variant="outline" onClick={onBack}>
          Back
        </Button>
      )}
      {children ?? <Button type="submit">Next: {steps[index + 1].title}</Button>}
    </div>
  )
}

function NetworkFields({ errors, onEdit }: { errors: Record<string, string>; onEdit: (name: string) => void }) {
  const field = (name: string) => ({
    id: `cluster-${name}`,
    name,
    label: labels[name],
    serverError: errors[name],
    onEdit,
    enterKeyHint: 'next' as const,
    ...identifierInput,
  })

  return (
    <>
      <TextField
        {...field('podNetworkCidr')}
        hint="Pods get their IP addresses from this network, and each node gets a /24 of it. It must not overlap the networks your servers use."
        constraintMessage="Enter an IPv4 network in CIDR notation, like 10.244.0.0/16."
        defaultValue="10.244.0.0/16"
        maxLength={18}
        pattern={cidrPattern}
      />
      <TextField
        {...field('serviceCidr')}
        hint="Services get their virtual IP addresses from this network."
        constraintMessage="Enter an IPv4 network in CIDR notation, like 10.96.0.0/12."
        defaultValue="10.96.0.0/12"
        maxLength={18}
        pattern={cidrPattern}
      />
      <TextField
        {...field('dnsDomain')}
        hint="Services get DNS names under this domain, like web.default.svc.cluster.local."
        constraintMessage="Enter a DNS domain, like cluster.local."
        defaultValue="cluster.local"
        maxLength={253}
      />
      <TextField
        {...field('controlPlaneEndpoint')}
        optional
        hint="A DNS name or IP address, with an optional port, that all control planes share, like k8s.example.com:6443. Set it now if you might add control planes later: kubeadm can't add it afterwards."
        constraintMessage="Enter a host name or an IP address, with an optional port."
        maxLength={259}
      />
    </>
  )
}

// Workers run the applications. Each gets the cluster's version and runtime, and its own SSH settings.
function WorkersStep({
  workers,
  draft,
  addRef,
  onAdd,
  onRemove,
  onAllowWorkloads,
  errors,
  onEdit,
}: {
  workers: Worker[]
  draft?: NewCluster
  addRef: RefObject<HTMLButtonElement | null>
  onAdd: () => void
  onRemove: (index: number) => void
  onAllowWorkloads: () => void
  errors: Record<string, string>
  onEdit: (name: string) => void
}) {
  return (
    <>
      {draft ? (
        <p className="text-sm text-muted-foreground">
          Each worker runs Kubernetes {draft.kubernetesVersion} with {runtimeLabels[draft.containerRuntime ?? ContainerRuntime.containerd]}, like
          the control plane, and joins it with kubeadm join. More can join later from the Nodes page.
        </p>
      ) : null}

      {workers.length === 0 ? (
        <NoWorkers workloadsOnControlPlane={draft?.scheduleOnControlPlane ?? false} onAllowWorkloads={onAllowWorkloads} />
      ) : (
        <>
          <SSHKeySection instructions="Velrod logs in to each worker with its own key. On each one, run this as the SSH user you enter for it:" />
          {/* An explicit role, since Safari drops the list semantics of a styled list */}
          <ol role="list" className="flex flex-col gap-3">
            {workers.map((worker, index) => (
              <WorkerCard
                key={worker.key}
                worker={worker}
                index={index}
                onRemove={() => onRemove(index)}
                errors={errors}
                onEdit={onEdit}
              />
            ))}
          </ol>
        </>
      )}

      <Button ref={addRef} type="button" variant="outline" onClick={onAdd} className="self-start">
        <PlusIcon aria-hidden="true" />
        Add worker
      </Button>
    </>
  )
}

function NoWorkers({
  workloadsOnControlPlane,
  onAllowWorkloads,
}: {
  workloadsOnControlPlane: boolean
  onAllowWorkloads: () => void
}) {
  if (workloadsOnControlPlane) {
    return (
      <p className="rounded-lg border border-dashed p-4 text-sm text-muted-foreground">
        No workers yet. The control plane runs your workloads too, so the cluster works on its own.
      </p>
    )
  }
  return (
    <div className="flex items-start gap-3 rounded-lg border border-dashed p-4 text-sm">
      <TriangleAlertIcon role="img" aria-label="Warning" className="mt-0.5 size-4 shrink-0 text-muted-foreground" />
      <p className="text-muted-foreground">
        No workers yet. Workloads are kept off the control plane, so Pods would have nowhere to run. Add a worker, or{' '}
        <button
          type="button"
          onClick={onAllowWorkloads}
          className="rounded-sm text-foreground underline underline-offset-4 outline-hidden hover:text-primary focus-visible:ring-3 focus-visible:ring-ring/50"
        >
          allow workloads on the control plane
        </button>
        .
      </p>
    </div>
  )
}

function WorkerCard({
  worker,
  index,
  onRemove,
  errors,
  onEdit,
}: {
  worker: Worker
  index: number
  onRemove: () => void
  errors: Record<string, string>
  onEdit: (name: string) => void
}) {
  const headingId = `worker-${worker.key}-heading`
  return (
    <li>
      <div role="group" aria-labelledby={headingId} className="flex flex-col gap-4 rounded-lg border p-4">
        <div className="flex items-center justify-between gap-2">
          {/* Takes focus when the worker before it is removed */}
          <h3 id={headingId} tabIndex={-1} className="text-sm font-medium outline-hidden">
            Worker {index + 1}
          </h3>
          <Button type="button" variant="ghost" size="sm" onClick={onRemove} className="-me-1.5 text-muted-foreground">
            <XIcon aria-hidden="true" />
            Remove<span className="sr-only"> worker {index + 1}</span>
          </Button>
        </div>
        {/* The control plane step explained each field, so these go without hints, two to a row */}
        <div className="grid gap-4 sm:grid-cols-2">
          <NodeFields
            idPrefix={`worker-${worker.key}`}
            namePrefix={workerPrefix(index)}
            compact
            internalIp
            defaults={worker.defaults}
            errors={errors}
            onEdit={onEdit}
          />
        </div>
      </div>
    </li>
  )
}

const Mono = ({ children }: { children: ReactNode }) => (
  <span className="font-mono text-[0.8125rem] wrap-anywhere">{children}</span>
)

function Review({ draft, onEdit }: { draft: NewCluster; onEdit: (step: number) => void }) {
  const [node, ...workers] = draft.nodes
  return (
    <div className="flex flex-col gap-3">
      <ReviewSection
        title="Cluster"
        onEdit={() => onEdit(0)}
        rows={[
          { term: labels.name, value: draft.name },
          { term: labels.kubernetesVersion, value: draft.kubernetesVersion },
          {
            term: labels.containerRuntime,
            value: draft.containerRuntime ? runtimeLabels[draft.containerRuntime] : '',
          },
        ]}
      />
      <ReviewSection
        title="Network"
        onEdit={() => onEdit(1)}
        rows={[
          { term: labels.cni, value: cniLabels[draft.cni] },
          { term: labels.podNetworkCidr, value: <Mono>{draft.podNetworkCidr}</Mono> },
          { term: labels.serviceCidr, value: <Mono>{draft.serviceCidr}</Mono> },
          { term: labels.dnsDomain, value: <Mono>{draft.dnsDomain}</Mono> },
          {
            term: labels.controlPlaneEndpoint,
            value: draft.controlPlaneEndpoint ? <Mono>{draft.controlPlaneEndpoint}</Mono> : 'None',
          },
        ]}
      />
      <ReviewSection
        title="Control plane"
        onEdit={() => onEdit(2)}
        rows={[
          { term: 'Node name', value: node.name },
          { term: 'Address', value: <Mono>{node.address}</Mono> },
          {
            term: 'SSH',
            value: (
              <>
                <Mono>{node.sshUser}</Mono> on port {node.sshPort}
              </>
            ),
          },
          {
            term: 'Internal IP',
            value: node.internalIp ? <Mono>{node.internalIp}</Mono> : 'The address of its default route',
          },
          {
            term: 'Workloads',
            value: draft.scheduleOnControlPlane ? 'Allowed on the control plane' : 'Kept off the control plane',
          },
        ]}
      />
      <ReviewSection
        title="Workers"
        onEdit={() => onEdit(workersStep)}
        rows={workers.map((worker) => ({
          term: worker.name,
          value: (
            <>
              <Mono>{worker.address}</Mono>, <Mono>{worker.sshUser}</Mono> on port {worker.sshPort}
              {worker.internalIp ? (
                <>
                  , internal IP <Mono>{worker.internalIp}</Mono>
                </>
              ) : null}
            </>
          ),
        }))}
        empty={
          draft.scheduleOnControlPlane
            ? 'None: the control plane runs your workloads.'
            : 'None, and workloads are kept off the control plane, so Pods would have nowhere to run.'
        }
      />
    </div>
  )
}

function ReviewSection({
  title,
  rows,
  empty,
  onEdit,
}: {
  title: string
  rows: { term: string; value: ReactNode }[]
  // Shown instead of the list when there are no rows
  empty?: ReactNode
  onEdit: () => void
}) {
  return (
    <section aria-label={title} className="rounded-lg border">
      <div className="flex items-center justify-between gap-2 border-b py-1.5 ps-4 pe-2">
        <h3 className="text-sm font-medium">{title}</h3>
        <Button type="button" variant="ghost" size="sm" onClick={onEdit}>
          Edit<span className="sr-only"> {title.toLowerCase()} settings</span>
        </Button>
      </div>
      {rows.length === 0 ? (
        <p className="px-4 py-3 text-sm text-muted-foreground">{empty}</p>
      ) : (
        <dl className="grid grid-cols-[minmax(0,10rem)_minmax(0,1fr)] gap-x-4 gap-y-2 px-4 py-3 text-sm">
          {rows.map(({ term, value }) => (
            <Fragment key={term}>
              <dt className="text-muted-foreground">{term}</dt>
              <dd>{value}</dd>
            </Fragment>
          ))}
        </dl>
      )}
    </section>
  )
}

// A native checkbox drawn by hand, so it follows the theme everywhere; forced colors get the system one back
function CheckboxField({ id, name, label, hint }: { id: string; name: string; label: string; hint: string }) {
  return (
    <div className="flex items-start gap-3">
      <span className="relative mt-0.5 flex size-4 shrink-0">
        <input
          type="checkbox"
          id={id}
          name={name}
          aria-describedby={`${id}-hint`}
          className="peer size-4 appearance-none rounded-[4px] border border-input bg-background outline-hidden checked:border-primary checked:bg-primary focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50 dark:bg-input/30 dark:checked:bg-primary forced-colors:appearance-auto"
        />
        <CheckIcon
          aria-hidden="true"
          strokeWidth={3}
          className="pointer-events-none absolute inset-0 m-auto hidden size-3 text-primary-foreground peer-checked:block forced-colors:hidden"
        />
      </span>
      <div className="flex flex-col gap-1">
        <Label htmlFor={id}>{label}</Label>
        <p id={`${id}-hint`} className="text-sm text-muted-foreground">
          {hint}
        </p>
      </div>
    </div>
  )
}
