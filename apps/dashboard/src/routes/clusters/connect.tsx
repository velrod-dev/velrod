import { useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute } from '@tanstack/react-router'
import { CircleAlertIcon, CircleCheckIcon, CircleDashedIcon, InfoIcon, LoaderCircleIcon } from 'lucide-react'
import { useRef, useState, type FormEvent } from 'react'
import {
  KubernetesVersion,
  getGetSSHKeySuspenseQueryOptions,
  type ControlPlaneLogin,
  type DiscoveredCluster,
} from '@/api/api.gen'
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
import { discoveredClusterQuery } from '@/lib/connect'
import { formSearch } from '@/lib/form-search'
import { nodeFieldLabels } from '@/lib/forms'
import { roleLabels } from '@/lib/nodes'

export const Route = createFileRoute('/clusters/connect')({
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
] as const

const clusterStep = 1

// Each message from the API continues its field's name
const labels = nodeFieldLabels()

// The login the first step's values make, by control name
function toLogin(values: Map<string, string>): ControlPlaneLogin {
  const text = (name: string) => values.get(name) ?? ''
  return { address: text('address'), sshPort: Number(text('sshPort')), sshUser: text('sshUser') }
}

// "1.35, 1.36 or 1.37", oldest first
const minor = (version: KubernetesVersion) => Number(version.split('.')[1])
const versionList = new Intl.ListFormat('en-GB', { type: 'disjunction' }).format(
  Object.values(KubernetesVersion).toSorted((a, b) => minor(a) - minor(b)),
)

function ConnectClusterPage() {
  const queryClient = useQueryClient()
  const rootRef = useRef<HTMLDivElement>(null)
  const announcerRef = useRef<HTMLDivElement>(null)
  useFieldValidity(rootRef, announcerRef)
  const serverErrors = useServerErrors(labels)
  const [formErrors, setFormErrors] = useState<string[]>([])
  // The server Velrod is reading the cluster from, while it is
  const [reading, setReading] = useState<string>()
  const { snapshot, values, show, step, stepperProps } = useSteps(steps, Route.useSearch())
  // The login the cluster step shows the cluster of, as the steps held when it opened
  const login = snapshot ? toLogin(snapshot) : undefined

  const read = async (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    // The button stays focusable while reading, so Enter in a field could submit again
    if (reading) return
    setFormErrors([])
    const next = toLogin(values())
    setReading(next.address)
    try {
      // Read even a cluster read before, which the person may have changed since
      await queryClient.fetchQuery({ ...discoveredClusterQuery(next), staleTime: 0 })
      show(clusterStep)
    } catch (err) {
      if (rootRef.current && err instanceof Error) setFormErrors(serverErrors.show(rootRef.current, err))
    } finally {
      setReading(undefined)
    }
  }

  const cluster = step(clusterStep)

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
        <LoginFields idPrefix="control-plane" errors={serverErrors.errors} onEdit={serverErrors.clear} />
        <FormErrors title="Couldn't read the cluster." errors={formErrors} />
        {/* There from the start, so what it says once a read starts is announced */}
        <div role="status">{reading ? <ReadingStatus address={reading} /> : null}</div>
      </Step>

      <Step {...cluster} cancelTo="/clusters" submit={null}>
        {login ? <FoundCluster login={login} open={!cluster.hidden} /> : null}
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
          with apt, such as Debian or Ubuntu. Velrod reads the cluster through its control plane over SSH, as root,
          and changes nothing on it.
        </p>
      </div>
    </section>
  )
}

function ReadingStatus({ address }: { address: string }) {
  return (
    <p className="flex items-center gap-2 text-sm text-muted-foreground">
      <LoaderCircleIcon aria-hidden="true" className="size-4 shrink-0 motion-safe:animate-spin" />
      Logging in to {address} and reading its cluster. This can take up to a minute.
    </p>
  )
}

// What the control plane says of its cluster, read again when the page reloads on this step
function FoundCluster({ login, open }: { login: ControlPlaneLogin; open: boolean }) {
  const found = useQuery({ ...discoveredClusterQuery(login), enabled: open })
  if (found.isError) {
    return (
      <>
        <FormErrors title="Couldn't read the cluster." errors={[found.error.message]} />
        <p className="text-sm text-muted-foreground">Go back to change the login, or to read the cluster again.</p>
      </>
    )
  }
  if (!found.data) return open ? <ReadingStatus address={login.address} /> : null

  const cluster = found.data
  return (
    <>
      {cluster.problems.length > 0 ? (
        <Problems problems={cluster.problems} />
      ) : (
        <p className="text-sm text-muted-foreground">
          This is the cluster as <Mono>{login.address}</Mono> describes it. Velrod read it without changing anything.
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
    { term: 'Cluster name', value: cluster.name },
    { term: 'Kubernetes version', value: cluster.release.replace(/^v/, '') },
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

function FoundNodes({ nodes }: { nodes: DiscoveredCluster['nodes'] }) {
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
