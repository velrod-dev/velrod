import { useQueryClient } from '@tanstack/react-query'
import { Link, createFileRoute, useNavigate } from '@tanstack/react-router'
import { InfoIcon, NetworkIcon } from 'lucide-react'
import { useEffect, useRef, useState, type FormEvent } from 'react'
import {
  getGetSSHKeySuspenseQueryOptions,
  getListClustersQueryKey,
  getListClustersSuspenseQueryOptions,
  getListNodesQueryKey,
  useCreateNode,
  useListClustersSuspense,
  type Cluster,
  type NewNode,
} from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { ChoiceGroup, type Choice } from '@/components/choice-group'
import { FieldErrorText, FormErrors } from '@/components/form-field'
import { LoadError } from '@/components/load-error'
import { NodeFields } from '@/components/node-fields'
import { Mono, ReviewSection } from '@/components/review-section'
import { SSHKeySection } from '@/components/ssh-key-section'
import { Step, Stepper } from '@/components/stepper'
import { Button, buttonVariants } from '@/components/ui/button'
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from '@/components/ui/empty'
import { Field, FieldDescription, FieldLabel } from '@/components/ui/field'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { useFieldValidity } from '@/hooks/use-field-validity'
import { useServerErrors } from '@/hooks/use-server-errors'
import { useSteps } from '@/hooks/use-steps'
import { cniLabels, nextWorkerName, nodeSummary, runtimeLabels } from '@/lib/clusters'
import { formSearch } from '@/lib/form-search'
import { nodeFieldLabels } from '@/lib/forms'
import { MAIN_CONTENT_ID } from '@/lib/landmarks'
import { requirePermission } from '@/lib/session'

export const Route = createFileRoute('/_signed-in/nodes/new')({
  beforeLoad: ({ context }) => requirePermission(context.permissions, 'operate', '/nodes'),
  staticData: { title: 'Add node' },
  head: () => ({ meta: [{ title: 'Add node | Velrod' }] }),
  // What the person has entered so far, by control name
  validateSearch: formSearch,
  // The key is created once when the API first starts, so it never goes stale
  loader: ({ context }) =>
    Promise.all([
      context.queryClient.query({ ...getGetSSHKeySuspenseQueryOptions(), staleTime: 'static' }),
      context.queryClient.query({ ...getListClustersSuspenseQueryOptions(), staleTime: 'static' }),
    ]),
  errorComponent: ({ error }) => (
    <LoadError title="Couldn't load the clusters or Velrod's SSH key." error={error} />
  ),
  component: NewNodePage,
})

const steps = [
  { id: 'cluster', title: 'Cluster' },
  { id: 'node', title: 'Node' },
  { id: 'review', title: 'Review' },
] as const

const nodeStep = 1
const reviewStep = steps.length - 1

// Up to this many clusters show as cards, so each one's details are visible; past it a select takes less room
const maxClusterCards = 5

// Each message from the API continues its field's name
const labels: Record<string, string> = { clusterId: 'Cluster', ...nodeFieldLabels() }

const clusterMessage = 'Choose the cluster the node joins.'

// The request the steps' values make, by control name
function toNewNode(values: Map<string, string>): NewNode {
  const text = (name: string) => values.get(name) ?? ''
  return {
    clusterId: text('clusterId'),
    name: text('name'),
    address: text('address'),
    sshPort: Number(text('sshPort')),
    sshUser: text('sshUser'),
    // Left out when empty, not sent as an empty string
    internalIp: text('internalIp').trim() || undefined,
  }
}

function NewNodePage() {
  const { data: clusters } = useListClustersSuspense({ query: { select: (res) => successData(res).items } })
  // A node always joins an existing cluster, so without one there is nothing to fill in yet
  return clusters.length === 0 ? <NoClusters /> : <AddNodeForm clusters={clusters} />
}

function NoClusters() {
  return (
    <Empty className="border border-dashed">
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <NetworkIcon aria-hidden="true" />
        </EmptyMedia>
        <EmptyTitle>
          <h2>No clusters yet</h2>
        </EmptyTitle>
        <EmptyDescription>
          Nodes join an existing cluster as workers, and there are no clusters yet. Create one, or connect one you
          already run, from the Clusters page.
        </EmptyDescription>
      </EmptyHeader>
      <EmptyContent>
        <Link to="/clusters" className={buttonVariants()}>
          Go to clusters
        </Link>
      </EmptyContent>
    </Empty>
  )
}

function AddNodeForm({ clusters }: { clusters: Cluster[] }) {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const createNode = useCreateNode()
  const rootRef = useRef<HTMLDivElement>(null)
  const announcerRef = useRef<HTMLDivElement>(null)
  useFieldValidity(rootRef, announcerRef)
  const serverErrors = useServerErrors(labels)
  const [formErrors, setFormErrors] = useState<string[]>([])
  const { snapshot, values, show, openFirstInvalid, step, stepOf, stepperProps } = useSteps(steps, Route.useSearch())
  // What the steps held when the current one opened, so the node step and the review show the cluster chosen
  const draft = snapshot ? toNewNode(snapshot) : undefined
  const cluster = clusters.find((c) => c.id === draft?.clusterId)
  useClusterDefaults(cluster)

  const add = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    setFormErrors([])
    if (openFirstInvalid(reviewStep)) return

    createNode.mutate(
      { data: toNewNode(values()) },
      {
        onSuccess: async (res) => {
          // Both lists are off screen, and the cluster's node count changed, so refetch them now
          await Promise.all(
            [getListNodesQueryKey(), getListClustersQueryKey()].map((queryKey) =>
              queryClient.invalidateQueries({ queryKey, refetchType: 'all' }),
            ),
          )
          const added = res.status === 201 ? res.data.name : undefined
          // In the form's place, so going back doesn't reopen it filled in
          await navigate({ to: '/nodes', search: { added }, replace: true })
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
    cancelTo: '/nodes' as const,
  })
  // With one cluster there is nothing to choose
  const onlyCluster = clusters.length === 1 ? clusters[0].id : undefined

  return (
    <div ref={rootRef} className="mx-auto flex w-full max-w-2xl flex-col gap-6">
      <Stepper {...stepperProps} />

      <Step {...stepProps(0)}>
        {/* Read once, before anything is filled in */}
        <JoinNotice />
        {clusters.length > maxClusterCards ? (
          <ClusterSelect
            clusters={clusters}
            defaultValue={onlyCluster}
            serverError={serverErrors.errors.clusterId}
            onEdit={serverErrors.clear}
          />
        ) : (
          <ChoiceGroup
            id="node-clusterId"
            name="clusterId"
            legend={labels.clusterId}
            hint="The node joins it as a worker, with its Kubernetes version and container runtime."
            choices={clusters.map(clusterChoice)}
            defaultValue={onlyCluster}
            required
            constraintMessage={clusterMessage}
            className="sm:grid-cols-2"
          />
        )}
      </Step>

      <Step {...stepProps(nodeStep)}>
        {cluster ? (
          <p className="text-sm text-muted-foreground">
            It runs Kubernetes {cluster.kubernetesVersion} with {runtimeLabels[cluster.containerRuntime]}, like the
            rest of {cluster.name}, and joins it with kubeadm join.
          </p>
        ) : null}
        <SSHKeySection />
        <NodeFields
          idPrefix="node"
          nameHint="Its Kubernetes node name: lowercase letters, digits and hyphens, like worker-1."
          internalIp
          internalIpHint="The IP address the cluster's other nodes reach it on. Leave it empty to use the address of its default route."
          errors={serverErrors.errors}
          onEdit={serverErrors.clear}
        />
      </Step>

      <Step
        {...stepProps(reviewStep)}
        onSubmit={add}
        submit={
          // Disabled only while a valid submission is in flight, to prevent double posts
          <Button type="submit" disabled={createNode.isPending}>
            {createNode.isPending ? 'Adding node…' : 'Add node'}
          </Button>
        }
      >
        {draft && cluster ? <Review draft={draft} cluster={cluster} onEdit={show} /> : null}
        <FormErrors title="Couldn't add the node." errors={formErrors} />
        {cluster ? (
          <p className="text-sm text-muted-foreground">
            {cluster.setUp
              ? `Velrod then checks the node over SSH, changing nothing on it, and compares it with ${cluster.name}'s other nodes, so it isn't a clone of one. Setting it up comes later.`
              : `It's checked, then set up, with the rest of ${cluster.name}, from the cluster's page.`}
          </p>
        ) : null}
      </Step>

      {/* Announces errors that appear when the user leaves a field */}
      <div ref={announcerRef} aria-live="polite" className="sr-only" />
    </div>
  )
}

// "Kubernetes 1.37 with containerd and Flannel. 1 control plane, 2 workers."
const clusterChoice = (cluster: Cluster): Choice<string> => ({
  value: cluster.id,
  label: cluster.name,
  description: `Kubernetes ${cluster.kubernetesVersion} with ${runtimeLabels[cluster.containerRuntime]} and ${cniLabels[cluster.cni]}. ${nodeSummary(cluster.nodes)}.`,
})

type NodeDefaults = { name: string; sshPort: string }

// The next free worker-N name in the cluster, and the SSH port of its newest node
function nodeDefaults(cluster: Cluster): NodeDefaults {
  const workers = cluster.nodes.filter((node) => node.role === 'worker').length
  return {
    name: nextWorkerName(
      cluster.nodes.map((node) => node.name),
      workers,
    ),
    sshPort: String(cluster.nodes.at(-1)?.sshPort ?? 22),
  }
}

// Fills in the chosen cluster's defaults, replacing only values that still hold the previous ones
function useClusterDefaults(cluster: Cluster | undefined) {
  const applied = useRef<NodeDefaults>({ name: '', sshPort: '22' })
  useEffect(() => {
    if (!cluster) return
    const next = nodeDefaults(cluster)
    for (const key of ['name', 'sshPort'] as const) {
      const input = document.getElementById(`node-${key}`)
      if (input instanceof HTMLInputElement && input.value === applied.current[key]) {
        input.value = next[key]
        // Restoring from the URL checked it while empty, leaving a message that no longer applies
        input.setCustomValidity('')
      }
    }
    applied.current = next
  }, [cluster])
}

function JoinNotice() {
  return (
    <section aria-labelledby="join-heading" className="flex items-start gap-3 rounded-lg border bg-muted/40 p-4 text-sm">
      <InfoIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-muted-foreground" />
      <div className="flex flex-col gap-1">
        <h3 id="join-heading" className="font-medium">
          Velrod joins nodes with kubeadm, on apt-based Linux{' '}
          <span className="font-normal text-muted-foreground">(more distributions will be supported)</span>
        </h3>
        <p className="text-muted-foreground">
          The node needs a distribution that installs packages with apt, such as Debian or Ubuntu, and must reach
          the cluster's other nodes over the network. Velrod logs in over SSH, prepares the system, installs the
          cluster's container runtime and Kubernetes packages, then runs kubeadm join.
        </p>
      </div>
    </section>
  )
}

// A native select, so it takes part in the form's own validation like the inputs do
function ClusterSelect({
  clusters,
  defaultValue,
  serverError,
  onEdit,
}: {
  clusters: Cluster[]
  defaultValue?: string
  serverError?: string
  onEdit: (name: string) => void
}) {
  const id = 'node-clusterId'
  const message = serverError ?? clusterMessage
  return (
    <Field>
      <FieldLabel htmlFor={id}>{labels.clusterId}</FieldLabel>
      <FieldDescription id={`${id}-hint`}>
        The node joins it as a worker, with its Kubernetes version and container runtime.
      </FieldDescription>
      <NativeSelect
        id={id}
        name="clusterId"
        required
        defaultValue={defaultValue ?? ''}
        aria-describedby={`${id}-hint`}
        data-error={`${id}-error`}
        className="peer w-full [&>select]:h-9 pointer-coarse:[&>select]:h-12"
        onInput={() => onEdit('clusterId')}
        onInvalid={(e) => {
          if (!e.currentTarget.validity.customError) e.currentTarget.setCustomValidity(message)
        }}
      >
        <NativeSelectOption value="">Choose a cluster</NativeSelectOption>
        {clusters.map((c) => (
          <NativeSelectOption key={c.id} value={c.id}>
            {c.name}
          </NativeSelectOption>
        ))}
      </NativeSelect>
      {/* The select sits in a wrapper, so the wrapper is the peer that reveals this */}
      <FieldErrorText id={`${id}-error`} className="peer-has-[select:user-invalid]:flex">
        {message}
      </FieldErrorText>
    </Field>
  )
}

function Review({ draft, cluster, onEdit }: { draft: NewNode; cluster: Cluster; onEdit: (step: number) => void }) {
  return (
    <div className="flex flex-col gap-3">
      <ReviewSection
        title="Cluster"
        onEdit={() => onEdit(0)}
        rows={[
          { term: 'Name', value: cluster.name },
          { term: 'Kubernetes version', value: cluster.kubernetesVersion },
          { term: 'Container runtime', value: runtimeLabels[cluster.containerRuntime] },
          { term: 'Pod network add-on', value: cniLabels[cluster.cni] },
        ]}
      />
      <ReviewSection
        title="Node"
        onEdit={() => onEdit(nodeStep)}
        rows={[
          { term: labels.name, value: draft.name },
          { term: 'Role', value: 'Worker' },
          { term: labels.address, value: <Mono>{draft.address}</Mono> },
          {
            term: 'SSH',
            value: (
              <>
                <Mono>{draft.sshUser}</Mono> on port {draft.sshPort}
              </>
            ),
          },
          {
            term: labels.internalIp,
            value: draft.internalIp ? <Mono>{draft.internalIp}</Mono> : 'The address of its default route',
          },
        ]}
      />
    </div>
  )
}
