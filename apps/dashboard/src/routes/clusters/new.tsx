import { useQueryClient } from '@tanstack/react-query'
import { createFileRoute, useNavigate } from '@tanstack/react-router'
import { CheckIcon, InfoIcon, PlusIcon, TriangleAlertIcon, XIcon } from 'lucide-react'
import { useRef, useState, type FormEvent, type RefObject } from 'react'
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
import { successData } from '@/api/fetch'
import { ChoiceGroup, type Choice } from '@/components/choice-group'
import { FormErrors, TextField } from '@/components/form-field'
import { LoadError } from '@/components/load-error'
import { NodeFields } from '@/components/node-fields'
import { Mono, ReviewSection } from '@/components/review-section'
import { SSHKeySection } from '@/components/ssh-key-section'
import { Step, Stepper } from '@/components/stepper'
import { Button } from '@/components/ui/button'
import { Label } from '@/components/ui/label'
import { useFieldValidity } from '@/hooks/use-field-validity'
import { useServerErrors } from '@/hooks/use-server-errors'
import { useSteps } from '@/hooks/use-steps'
import { cniLabels, nextWorkerName, runtimeLabels } from '@/lib/clusters'
import { formSearch, type FormSearch } from '@/lib/form-search'
import { identifierInput, nodeFieldLabels } from '@/lib/forms'
import { MAIN_CONTENT_ID } from '@/lib/landmarks'

export const Route = createFileRoute('/clusters/new')({
  staticData: { title: 'Create cluster' },
  head: () => ({ meta: [{ title: 'Create cluster | Velrod' }] }),
  // What the person has entered so far, by control name
  validateSearch: formSearch,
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

type Worker = { key: number }

// The API takes up to 500 nodes, the control plane among them
const maxWorkers = 499

// As many workers as the search params have values for, by the highest index named
function savedWorkers(search: FormSearch): Worker[] {
  const indexes = Object.keys(search).map((key) => Number(/^nodes\[(\d+)\]\./.exec(key)?.[1] ?? 0))
  return Array.from({ length: Math.min(Math.max(0, ...indexes), maxWorkers) }, (_, key) => ({ key }))
}

const setValue = (id: string, value: string) => {
  const input = document.getElementById(id)
  if (input instanceof HTMLInputElement) input.value = value
}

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

// The request the steps' values make, by control name
function toNewCluster(values: Map<string, string>): NewCluster {
  const text = (name: string) => values.get(name) ?? ''
  // Every node has a name field, and the control plane comes first
  const workerCount = [...values.keys()].filter((key) => /^nodes\[\d+\]\.name$/.test(key)).length - 1
  // Optional fields left empty are left out, not sent as empty strings
  const optional = (name: string) => text(name).trim() || undefined
  const node = (prefix: string) => ({
    name: text(`${prefix}name`),
    address: text(`${prefix}address`),
    sshPort: Number(text(`${prefix}sshPort`)),
    sshUser: text(`${prefix}sshUser`),
    internalIp: optional(`${prefix}internalIp`),
  })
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
    kubectlForSshUser: values.has('kubectlForSshUser'),
    nodes: [
      { role: 'control-plane', ...node(controlPlane) },
      ...Array.from({ length: Math.max(workerCount, 0) }, (_, i) => ({ role: 'worker' as const, ...node(workerPrefix(i)) })),
    ],
  }
}

function NewClusterPage() {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const createCluster = useCreateCluster()
  const rootRef = useRef<HTMLDivElement>(null)
  const announcerRef = useRef<HTMLDivElement>(null)
  const addWorkerRef = useRef<HTMLButtonElement>(null)
  const search = Route.useSearch()
  // Drawn before useSteps restores their values
  const [workers, setWorkers] = useState(() => savedWorkers(search))
  const nextWorkerKey = useRef(workers.length)
  useFieldValidity(rootRef, announcerRef)
  const serverErrors = useServerErrors({
    ...labels,
    ...Object.assign({}, ...workers.map((_, i) => nodeFieldLabels(workerPrefix(i)))),
  })
  const [formErrors, setFormErrors] = useState<string[]>([])
  const { snapshot, values, save, show, openFirstInvalid, step, form, stepOf, stepperProps } = useSteps(steps, search)
  // What the steps held when the current one opened: the workers step and the review show earlier choices
  const draft = snapshot ? toNewCluster(snapshot) : undefined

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
    const entered = values()
    const previous = workers.length > 0 ? workerPrefix(workers.length - 1) : controlPlane
    const names = [...entered].filter(([key]) => key.endsWith('].name')).map(([, value]) => value)
    const key = nextWorkerKey.current++
    flushSync(() => setWorkers((list) => [...list, { key }]))
    // Filled in rather than drawn, so the URL keeps them like typed values
    setValue(`worker-${key}-name`, nextWorkerName(names, workers.length))
    setValue(`worker-${key}-sshPort`, entered.get(`${previous}sshPort`) || '22')
    // Its name is already filled in, so start at its address
    document.getElementById(`worker-${key}-address`)?.focus()
    save()
  }

  const removeWorker = (index: number) => {
    const removed = workers[index]
    const name = (document.getElementById(`worker-${removed.key}-name`) as HTMLInputElement | null)?.value
    // The workers after it move up an index, so server errors named by index no longer line up
    serverErrors.reset()
    form(workersStep)?.querySelectorAll('input').forEach((input) => input.setCustomValidity(''))
    flushSync(() => setWorkers((list) => list.filter((w) => w.key !== removed.key)))
    // Focus stays where the worker was: on the one that took its place, the one before it, or the add button
    const neighbor = workers[index + 1] ?? workers[index - 1]
    const target = neighbor ? document.getElementById(`worker-${neighbor.key}-heading`) : addWorkerRef.current
    target?.focus()
    announce(`Removed ${name || `worker ${index + 1}`}.`)
    save()
  }

  const create = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    setFormErrors([])
    if (openFirstInvalid(reviewStep)) return

    createCluster.mutate(
      { data: toNewCluster(values()) },
      {
        onSuccess: async (res) => {
          // Both lists are off screen, so refetch them now rather than show stale ones first
          await Promise.all(
            [getListClustersQueryKey(), getListNodesQueryKey()].map((queryKey) =>
              queryClient.invalidateQueries({ queryKey, refetchType: 'all' }),
            ),
          )
          // On to the new cluster, in the form's place, so going back doesn't reopen it filled in
          await navigate({ to: '/clusters/$clusterId', params: { clusterId: successData(res).id }, replace: true })
          // The submit button is gone, so start the new page from its title
          document.getElementById(MAIN_CONTENT_ID)?.focus()
        },
        onError: (err) => {
          if (!rootRef.current) return
          // Each rejected field opens on its own step
          const reveal = (control: HTMLElement) => {
            const index = stepOf(control)
            if (index !== -1) show(index, false)
          }
          setFormErrors(serverErrors.show(rootRef.current, err, reveal))
        },
      },
    )
  }

  const stepProps = (index: number) => ({
    ...step(index),
    cancelTo: '/clusters' as const,
  })
  const errorProps = { errors: serverErrors.errors, onEdit: serverErrors.clear }

  return (
    <div ref={rootRef} className="mx-auto flex w-full max-w-2xl flex-col gap-6">
      <Stepper {...stepperProps} />

      <Step {...stepProps(0)}>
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
      </Step>

      <Step {...stepProps(1)}>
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
      </Step>

      <Step {...stepProps(controlPlaneStep)}>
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
        <CheckboxField
          id="cluster-kubectlForSshUser"
          name="kubectlForSshUser"
          label="Let the SSH user run kubectl"
          hint="Root can run kubectl on the control plane, with KUBECONFIG=/etc/kubernetes/admin.conf. Allow this to let the SSH user run it too: setup gives it a copy of that admin kubeconfig, in ~/.kube/config, which grants full control of the cluster."
        />
      </Step>

      <Step {...stepProps(workersStep)}>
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
      </Step>

      <Step
        {...stepProps(reviewStep)}
        onSubmit={create}
        submit={
          // Disabled only while a valid submission is in flight, to prevent double posts
          <Button type="submit" disabled={createCluster.isPending}>
            {createCluster.isPending ? 'Creating cluster…' : 'Create cluster'}
          </Button>
        }
      >
        {draft ? <Review draft={draft} onEdit={show} /> : null}
        <FormErrors title="Couldn't create the cluster." errors={formErrors} />
        <p className="text-sm text-muted-foreground">
          Velrod then checks each node over SSH, changing nothing on it, and shows you what it finds. Setting the
          cluster up comes later.
        </p>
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
        <h3 id="kubeadm-heading" className="font-medium">
          Velrod sets up clusters with kubeadm, on apt-based Linux{' '}
          <span className="font-normal text-muted-foreground">(more distributions will be supported)</span>
        </h3>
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
            errors={errors}
            onEdit={onEdit}
          />
        </div>
      </div>
    </li>
  )
}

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
          {
            term: 'kubectl',
            value:
              draft.kubectlForSshUser && node.sshUser !== 'root' ? (
                <>
                  Root and <Mono>{node.sshUser}</Mono>
                </>
              ) : (
                'Root only'
              ),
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

// A native checkbox drawn by hand, so it follows the theme everywhere; forced colors get the system one back. The box
// and its label are one target, tall enough for a finger on touch screens.
function CheckboxField({ id, name, label, hint }: { id: string; name: string; label: string; hint: string }) {
  return (
    <div className="flex flex-col gap-1">
      <Label htmlFor={id} className="min-h-6 cursor-pointer gap-3 pointer-coarse:min-h-11">
        <span className="relative flex size-4 shrink-0">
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
        {label}
      </Label>
      <p id={`${id}-hint`} className="ps-7 text-sm text-muted-foreground">
        {hint}
      </p>
    </div>
  )
}
