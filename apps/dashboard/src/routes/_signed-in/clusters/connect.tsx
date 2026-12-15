import { useQuery, useQueryClient, type UseQueryResult } from '@tanstack/react-query'
import { createFileRoute, useNavigate } from '@tanstack/react-router'
import { CircleAlertIcon, CircleCheckIcon, CircleDashedIcon, InfoIcon, LoaderCircleIcon } from 'lucide-react'
import { useLayoutEffect, useRef, useState, type FormEvent, type ReactNode } from 'react'
import {
  KubernetesVersion,
  getGetSSHKeySuspenseQueryOptions,
  getListClustersQueryKey,
  getListNodesQueryKey,
  useConnectCluster,
  type ConnectCluster,
  type ControlPlaneLogin,
  type DiscoveredCluster,
  type DiscoveredNode,
} from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { ClusterNameField, clusterNameLabel } from '@/components/cluster-name-field'
import {
  DataTable,
  DataTableBody,
  DataTableCell,
  DataTableHeader,
  DataTableRow,
  DataTableRowHeader,
} from '@/components/data-table'
import { FormErrors } from '@/components/form-field'
import { LoadError } from '@/components/load-error'
import { LoginFields } from '@/components/node-fields'
import { Mono, ReviewSection } from '@/components/review-section'
import { SSHKeySection } from '@/components/ssh-key-section'
import { Step, Stepper } from '@/components/stepper'
import { Button } from '@/components/ui/button'
import { TableHead, TableRow } from '@/components/ui/table'
import { useFieldValidity } from '@/hooks/use-field-validity'
import { useServerErrors } from '@/hooks/use-server-errors'
import { useSteps } from '@/hooks/use-steps'
import { cniLabels, runtimeLabels } from '@/lib/clusters'
import {
  asControlPlaneErrors,
  discoveredClusterQuery,
  loginPrefix,
  nodeProblems,
  toConnectCluster,
  toLogin,
} from '@/lib/connect'
import { formSearch, restoreValues } from '@/lib/form-search'
import { nodeFieldLabels } from '@/lib/forms'
import { MAIN_CONTENT_ID } from '@/lib/landmarks'
import { roleLabels } from '@/lib/nodes'
import { requirePermission } from '@/lib/session'

export const Route = createFileRoute('/_signed-in/clusters/connect')({
  beforeLoad: ({ context }) => requirePermission(context.permissions, 'operate', '/clusters'),
  staticData: { title: 'Connect existing cluster' },
  head: () => ({ meta: [{ title: 'Connect existing cluster | Velrod' }] }),
  // What the person has entered so far, by control name
  validateSearch: formSearch,
  // The key is created once when the API first starts, so it never goes stale
  loader: ({ context }) =>
    context.queryClient.query({ ...getGetSSHKeySuspenseQueryOptions(), staleTime: 'static' }),
  errorComponent: ({ error }) => <LoadError title="Couldn't load Velrod's SSH key." error={error} />,
  component: ConnectClusterPage,
})

const steps = [
  { id: 'control-plane', title: 'Control plane' },
  { id: 'cluster', title: 'Cluster' },
  { id: 'workers', title: 'Workers' },
  { id: 'review', title: 'Review' },
] as const

const clusterStep = 1
const workersStep = 2
const reviewStep = steps.length - 1

// No login yet: a key for the query, which waits for one
const noLogin: ControlPlaneLogin = { address: '', sshUser: '' }

// "1.35, 1.36 or 1.37", oldest first
const minor = (version: KubernetesVersion) => Number(version.split('.')[1])
const versionList = new Intl.ListFormat('en-GB', { type: 'disjunction' }).format(
  Object.values(KubernetesVersion).toSorted((a, b) => minor(a) - minor(b)),
)

const release = (cluster: DiscoveredCluster) => cluster.release.replace(/^v/, '')

function ConnectClusterPage() {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const connectCluster = useConnectCluster()
  const rootRef = useRef<HTMLDivElement>(null)
  const announcerRef = useRef<HTMLDivElement>(null)
  useFieldValidity(rootRef, announcerRef)
  const search = Route.useSearch()
  const { snapshot, values, refresh, show, openFirstInvalid, step, form, stepOf, stepperProps } = useSteps(steps, search)
  // The login the later steps show the cluster of, as the steps held when the current one opened
  const login = snapshot ? toLogin(snapshot) : undefined
  // Read once the form is past its first step, which reads it itself; a reload there reads it again
  const found = useQuery({
    ...discoveredClusterQuery(login ?? noLogin),
    enabled: login !== undefined && stepperProps.current > 0,
  })
  const cluster = found.data
  // One Velrod can connect, which has its one control plane; the steps past the cluster's are drawn only for it
  const connectable = cluster && cluster.problems.length === 0 ? cluster : undefined
  const serverErrors = useServerErrors({
    name: clusterNameLabel,
    ...Object.assign({}, ...(cluster?.nodes ?? [undefined]).map((_, i) => nodeFieldLabels(loginPrefix(i)))),
  })
  const [readErrors, setReadErrors] = useState<string[]>([])
  const [connectErrors, setConnectErrors] = useState<string[]>([])
  // Why each node's login failed, by its index, when the server last refused to connect the cluster
  const [problems, setProblems] = useState(new Map<number, string>())
  // The server Velrod is reading the cluster from, while it is
  const [reading, setReading] = useState<string>()

  // The login the saved values were entered with: the first step's as the form first holds one, defaults filled in
  const savedFor = useRef<ControlPlaneLogin>(undefined)
  useLayoutEffect(() => {
    if (login && !savedFor.current) savedFor.current = login
  }, [login])
  // Fields drawn from what was read come after useSteps restored the form, so they take their saved values once drawn,
  // for a cluster that can be connected, and only when it was read through the login they were saved with
  const [opened] = useState(search)
  const restored = useRef(false)
  useLayoutEffect(() => {
    if (!connectable || !login || restored.current) return
    restored.current = true
    const saved = savedFor.current
    if (!saved || login.address !== saved.address || login.sshPort !== saved.sshPort || login.sshUser !== saved.sshUser) return
    for (const index of [clusterStep, workersStep]) {
      const stepForm = form(index)
      if (stepForm) restoreValues(stepForm, opened)
    }
    // The review shows the snapshot, which useSteps took before these fields were drawn
    refresh()
  }, [connectable, login, form, opened, refresh])

  const read = async (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    // The button stays focusable while reading, so Enter in a field could submit again
    if (reading) return
    setReadErrors([])
    const next = toLogin(values())
    setReading(next.address)
    try {
      // Read even a cluster read before, which the person may have changed since
      await queryClient.fetchQuery({ ...discoveredClusterQuery(next), staleTime: 0 })
      show(clusterStep)
    } catch (err) {
      if (rootRef.current && err instanceof Error) {
        setReadErrors(serverErrors.show(rootRef.current, asControlPlaneErrors(err)))
      }
    } finally {
      setReading(undefined)
    }
  }

  const connect = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    // As with reading, the button stays focusable while connecting
    if (connectCluster.isPending || !cluster) return
    setConnectErrors([])
    setProblems(new Map())
    if (openFirstInvalid(reviewStep)) return

    connectCluster.mutate(
      { data: toConnectCluster(values(), cluster) },
      {
        onSuccess: async (res) => {
          // Both lists are off screen, so refetch them now rather than show stale ones first
          await Promise.all(
            [getListClustersQueryKey(), getListNodesQueryKey()].map((queryKey) =>
              queryClient.invalidateQueries({ queryKey, refetchType: 'all' }),
            ),
          )
          // On to the cluster, in the form's place, so going back doesn't reopen it filled in
          await navigate({ to: '/clusters/$clusterId', params: { clusterId: successData(res).id }, replace: true })
          // The submit button is gone, so start the new page from its title
          document.getElementById(MAIN_CONTENT_ID)?.focus()
        },
        onError: (err) => {
          // A login that failed is down to the server, not the fields, so it's said beside the node without blocking them
          const failed = nodeProblems(err)
          if (failed.size > 0) {
            setProblems(failed)
            setConnectErrors([...failed].map(([i, why]) => `${cluster.nodes[i]?.name ?? `Node ${i + 1}`}: ${why}`))
            return
          }
          if (!rootRef.current) return
          // Each rejected field opens on its own step
          const reveal = (control: HTMLElement) => {
            const index = stepOf(control)
            if (index !== -1) show(index, false)
          }
          setConnectErrors(serverErrors.show(rootRef.current, err, reveal))
        },
      },
    )
  }

  const draft = snapshot && cluster ? toConnectCluster(snapshot, cluster) : undefined
  const errorProps = { errors: serverErrors.errors, onEdit: serverErrors.clear }
  // The control plane's SSH settings, which each worker starts with
  const controlPlane = { sshPort: String(login?.sshPort ?? 22), sshUser: login?.sshUser }
  // Waiting for the cluster, or why it couldn't be read, on a step that shows it
  const pending = (
    <ReadState found={found} address={login?.address ?? ''} open={stepperProps.current >= clusterStep} />
  )

  return (
    <div ref={rootRef} className="mx-auto flex w-full max-w-2xl flex-col gap-6">
      <Stepper {...stepperProps} />

      <Step
        {...step(0)}
        cancelTo="/clusters"
        onSubmit={read}
        submit={
          // aria-disabled rather than disabled while reading, which would drop focus to the page for up to a minute
          <Button type="submit" aria-disabled={reading !== undefined} className="aria-disabled:opacity-50">
            {reading ? 'Reading cluster…' : 'Read cluster'}
          </Button>
        }
      >
        <ConnectNotice />
        <SSHKeySection instructions="Velrod logs in with its own key. On the control plane, run this as the SSH user you enter below:" />
        <LoginFields idPrefix="control-plane" namePrefix={loginPrefix(0)} {...errorProps} />
        <FormErrors title="Couldn't read the cluster." errors={readErrors} />
        {/* There from the start, so what it says once a read starts is announced; out of the flow while empty */}
        <div role="status" className="empty:sr-only">
          {reading ? <Busy>Logging in to {reading} and reading its cluster. This can take up to a minute.</Busy> : null}
        </div>
      </Step>

      {/* A cluster Velrod can't connect, or not read yet, has no way on */}
      <Step
        {...step(clusterStep)}
        cancelTo="/clusters"
        submit={cluster && cluster.problems.length === 0 ? undefined : null}
      >
        {cluster && login ? (
          <>
            <FoundCluster cluster={cluster} address={login.address} />
            {cluster.problems.length === 0 ? (
              <ClusterNameField
                hint={
                  <>
                    The name Velrod shows the cluster by. kubeadm calls it <Mono>{cluster.name}</Mono>.
                  </>
                }
                defaultValue={cluster.name}
                serverError={serverErrors.errors.name}
                onEdit={serverErrors.clear}
              />
            ) : null}
          </>
        ) : (
          pending
        )}
      </Step>

      <Step {...step(workersStep)} cancelTo="/clusters">
        {connectable ? (
          <Workers nodes={connectable.nodes} defaults={controlPlane} problems={problems} {...errorProps} />
        ) : (
          pending
        )}
      </Step>

      <Step
        {...step(reviewStep)}
        cancelTo="/clusters"
        onSubmit={connect}
        submit={
          <Button type="submit" aria-disabled={connectCluster.isPending} className="aria-disabled:opacity-50">
            {connectCluster.isPending ? 'Connecting cluster…' : 'Connect cluster'}
          </Button>
        }
      >
        {connectable && draft ? <Review cluster={connectable} draft={draft} onEdit={show} /> : pending}
        <FormErrors title="Couldn't connect the cluster." errors={connectErrors} />
        <p className="text-sm text-muted-foreground">
          Velrod then logs in to each node as root, checks that it's the server its Node runs on, adds a read-only
          account to the cluster for reading its nodes' usage, and records the cluster as set up. It changes nothing
          on the nodes, and checks and sets up only the workers you add later.
        </p>
        <div role="status" className="empty:sr-only">
          {connectCluster.isPending ? (
            <Busy>Logging in to each node and connecting the cluster. This can take up to two minutes.</Busy>
          ) : null}
        </div>
      </Step>

      {/* Announces errors that appear when the user leaves a field */}
      <div ref={announcerRef} aria-live="polite" className="sr-only" />
    </div>
  )
}

function ConnectNotice() {
  return (
    <section
      aria-labelledby="connect-notice-heading"
      className="flex items-start gap-3 rounded-lg border bg-muted/40 p-4 text-sm"
    >
      <InfoIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-muted-foreground" />
      <div className="flex flex-col gap-1">
        <h3 id="connect-notice-heading" className="font-medium">
          Velrod connects clusters that it can manage
        </h3>
        <p className="text-muted-foreground">
          That's a cluster kubeadm made, with one control plane, running Kubernetes {versionList} with containerd or
          CRI-O, and Flannel or Cilium, on IPv4 networks. Its nodes need a Linux distribution that installs packages
          with apt, such as Debian or Ubuntu. Velrod reads the cluster through its control plane over SSH, as root.
          Connecting it adds only a read-only account to the cluster, for reading its nodes' usage.
        </p>
      </div>
    </section>
  )
}

function Busy({ children }: { children: ReactNode }) {
  return (
    <p className="flex items-center gap-2 text-sm text-muted-foreground">
      <LoaderCircleIcon aria-hidden="true" className="size-4 shrink-0 motion-safe:animate-spin" />
      <span>{children}</span>
    </p>
  )
}

// Reading the cluster again, as after a reload part way through, or why it couldn't be
function ReadState({ found, address, open }: { found: UseQueryResult<DiscoveredCluster>; address: string; open: boolean }) {
  if (found.isError) {
    return (
      <>
        <FormErrors title="Couldn't read the cluster." errors={[found.error.message]} />
        <p className="text-sm text-muted-foreground">Go back to change the login, or to read the cluster again.</p>
      </>
    )
  }
  if (!open) return null
  // Read, but with problems, as when a reload finds the cluster changed since
  if (found.data) {
    return <p className="text-sm text-muted-foreground">Velrod can't connect this cluster. Go back to the Cluster step to see why.</p>
  }
  return <Busy>Logging in to {address} and reading its cluster. This can take up to a minute.</Busy>
}

// What the control plane says of its cluster
function FoundCluster({ cluster, address }: { cluster: DiscoveredCluster; address: string }) {
  return (
    <>
      {cluster.problems.length > 0 ? (
        <Problems problems={cluster.problems} />
      ) : (
        <p className="text-sm text-muted-foreground">
          This is the cluster as <Mono>{address}</Mono> describes it. Velrod read it without changing anything.
        </p>
      )}
      <ReviewSection title="Settings" rows={settingRows(cluster)} />
      <FoundNodes nodes={cluster.nodes} />
    </>
  )
}

// Every reason Velrod can't connect the cluster, which the person fixes on the cluster before reading it again
function Problems({ problems }: { problems: string[] }) {
  return (
    <section
      aria-labelledby="problems-heading"
      className="flex items-start gap-3 rounded-lg border border-destructive/40 p-4 text-sm"
    >
      <CircleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-destructive" />
      <div className="flex flex-col gap-2">
        <h3 id="problems-heading" className="font-medium">
          Velrod can't connect this cluster
        </h3>
        <ul className="flex list-disc flex-col gap-1 ps-4 text-muted-foreground">
          {problems.map((problem) => (
            <li key={problem}>{problem}</li>
          ))}
        </ul>
        <p className="text-muted-foreground">Fix them on the cluster, then go back and read it again.</p>
      </div>
    </section>
  )
}

const unknown = 'Unknown'

function settingRows(cluster: DiscoveredCluster) {
  const network = (cidr?: string) => (cidr ? <Mono>{cidr}</Mono> : unknown)
  return [
    { term: clusterNameLabel, value: cluster.name },
    { term: 'Kubernetes version', value: release(cluster) },
    { term: 'Container runtime', value: cluster.containerRuntime ? runtimeLabels[cluster.containerRuntime] : unknown },
    { term: 'Pod network add-on', value: cluster.cni ? cniLabels[cluster.cni] : unknown },
    { term: 'Pod network', value: network(cluster.podNetworkCidr) },
    { term: 'Service network', value: network(cluster.serviceCidr) },
    { term: 'DNS domain', value: <Mono>{cluster.dnsDomain}</Mono> },
    {
      term: 'Control plane endpoint',
      value: cluster.controlPlaneEndpoint ? <Mono>{cluster.controlPlaneEndpoint}</Mono> : 'None',
    },
    {
      term: 'Workloads',
      value: cluster.scheduleOnControlPlane ? 'Allowed on the control plane' : 'Kept off the control plane',
    },
  ]
}

function FoundNodes({ nodes }: { nodes: DiscoveredNode[] }) {
  return (
    // The table is a named region of its own, so this is no landmark
    <div className="flex flex-col gap-2">
      <h3 className="text-sm font-medium">Nodes</h3>
      <DataTable caption="Nodes">
        <DataTableHeader>
          <TableRow>
            <TableHead scope="col" className="px-4">
              Name
            </TableHead>
            <TableHead scope="col">Role</TableHead>
            <TableHead scope="col">Internal IP</TableHead>
            <TableHead scope="col" className="pe-4">
              Status
            </TableHead>
          </TableRow>
        </DataTableHeader>
        <DataTableBody>
          {nodes.map((node) => (
            <DataTableRow key={node.name}>
              <DataTableRowHeader>{node.name}</DataTableRowHeader>
              <DataTableCell label="Role">{roleLabels[node.role]}</DataTableCell>
              <DataTableCell label="Internal IP">
                {node.internalIp ? <Mono>{node.internalIp}</Mono> : 'None'}
              </DataTableCell>
              <DataTableCell label="Status" className="pe-4">
                {/* The word carries the meaning, so the icon is hidden */}
                <span className="inline-flex items-center gap-1.5">
                  {node.ready ? (
                    <CircleCheckIcon aria-hidden="true" className="size-4 shrink-0 text-success" />
                  ) : (
                    <CircleDashedIcon aria-hidden="true" className="size-4 shrink-0 text-muted-foreground" />
                  )}
                  {node.ready ? 'Ready' : 'Not ready'}
                </span>
              </DataTableCell>
            </DataTableRow>
          ))}
        </DataTableBody>
      </DataTable>
    </div>
  )
}

// A login for each worker, which starts at its internal IP with the control plane's SSH settings
function Workers({
  nodes,
  defaults,
  problems,
  errors,
  onEdit,
}: {
  nodes: DiscoveredNode[]
  defaults: { sshPort: string; sshUser?: string }
  problems: Map<number, string>
  errors: Record<string, string>
  onEdit: (name: string) => void
}) {
  // The control plane comes first, and its login is the first step's
  const workers = nodes.slice(1)
  if (workers.length === 0) {
    return (
      <p className="rounded-lg border border-dashed p-4 text-sm text-muted-foreground">
        The cluster has no workers, so the control plane's login is the only one Velrod needs.
      </p>
    )
  }
  return (
    <>
      <p className="text-sm text-muted-foreground">
        Velrod logs in to each worker as root, or with passwordless sudo, and checks that it's the server its Node runs
        on. Each login is filled in with the Node's internal IP and the control plane's SSH port and user.
      </p>
      <SSHKeySection instructions="Velrod logs in to each worker with its own key. On each one, run this as the SSH user you enter for it:" />
      {/* An explicit role, since Safari drops the list semantics of a styled list */}
      <ol role="list" className="flex flex-col gap-3">
        {workers.map((node, i) => (
          <WorkerLogin
            key={node.name}
            node={node}
            index={i + 1}
            defaults={{ ...defaults, address: node.internalIp }}
            problem={problems.get(i + 1)}
            errors={errors}
            onEdit={onEdit}
          />
        ))}
      </ol>
    </>
  )
}

function WorkerLogin({
  node,
  index,
  defaults,
  problem,
  errors,
  onEdit,
}: {
  node: DiscoveredNode
  // Its place among the cluster's Nodes, which names its fields
  index: number
  defaults: { address?: string; sshPort: string; sshUser?: string }
  problem?: string
  errors: Record<string, string>
  onEdit: (name: string) => void
}) {
  const headingId = `worker-${node.name}-heading`
  const problemId = `worker-${node.name}-problem`
  return (
    <li>
      {/* Why its login failed is read on entering the card, beside the fields it may not be about */}
      <div
        role="group"
        aria-labelledby={headingId}
        aria-describedby={problem ? problemId : undefined}
        className="flex flex-col gap-4 rounded-lg border p-4"
      >
        <h3 id={headingId} className="text-sm font-medium">
          {node.name}
        </h3>
        {problem ? (
          <p id={problemId} className="flex items-start gap-1.5 text-sm text-destructive">
            <CircleAlertIcon role="img" aria-label="Error" className="mt-0.5 size-4 shrink-0" />
            <span>{problem}</span>
          </p>
        ) : null}
        {/* The first step explained each field, so these go without hints, two to a row */}
        <div className="grid gap-4 sm:grid-cols-2">
          <LoginFields
            idPrefix={`worker-${node.name}`}
            namePrefix={loginPrefix(index)}
            compact
            defaults={defaults}
            errors={errors}
            onEdit={onEdit}
          />
        </div>
      </div>
    </li>
  )
}

function Review({
  cluster,
  draft,
  onEdit,
}: {
  cluster: DiscoveredCluster
  draft: ConnectCluster
  onEdit: (step: number) => void
}) {
  const [controlPlane, ...workers] = draft.nodes
  const ssh = (node: ConnectCluster['nodes'][number]) => (
    <>
      <Mono>{node.sshUser}</Mono> on port {node.sshPort}
    </>
  )
  return (
    <div className="flex flex-col gap-3">
      <ReviewSection
        title="Cluster"
        onEdit={() => onEdit(clusterStep)}
        rows={[
          { term: clusterNameLabel, value: draft.name },
          { term: 'Kubernetes version', value: release(cluster) },
          {
            term: 'Container runtime',
            value: cluster.containerRuntime ? runtimeLabels[cluster.containerRuntime] : unknown,
          },
          { term: 'Pod network add-on', value: cluster.cni ? cniLabels[cluster.cni] : unknown },
        ]}
      />
      <ReviewSection
        title="Control plane"
        onEdit={() => onEdit(0)}
        rows={[
          { term: 'Node name', value: controlPlane.name },
          { term: 'Address', value: <Mono>{controlPlane.address}</Mono> },
          { term: 'SSH', value: ssh(controlPlane) },
        ]}
      />
      <ReviewSection
        title="Workers"
        onEdit={() => onEdit(workersStep)}
        rows={workers.map((worker) => ({
          term: worker.name,
          value: (
            <>
              <Mono>{worker.address}</Mono>, {ssh(worker)}
            </>
          ),
        }))}
        empty="None."
      />
    </div>
  )
}
