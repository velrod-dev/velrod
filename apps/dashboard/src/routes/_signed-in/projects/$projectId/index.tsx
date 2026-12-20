import { useSuspenseQuery } from '@tanstack/react-query'
import { Link, createFileRoute } from '@tanstack/react-router'
import { LayersIcon } from 'lucide-react'
import { getGetClusterSuspenseQueryOptions, type Cluster, type NodeSummary } from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { PageBody } from '@/components/page-body'
import { StateBadge } from '@/components/state-badge'
import { Facts } from '@/components/status'
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from '@/components/ui/empty'
import { dayFormat, nameList } from '@/lib/format'
import { nodesQuery, useLiveUpdates } from '@/lib/metrics'
import { projectQuery, projectState } from '@/lib/projects'
import { textLink } from '@/lib/styles'

// A project: where it runs, how its namespace keeps its services apart, and its services
export const Route = createFileRoute('/_signed-in/projects/$projectId/')({
  staticData: { fill: true, live: true },
  loader: async ({ context: { queryClient }, params: { projectId } }) => {
    const project = await queryClient.query(projectQuery(projectId))
    await Promise.all([
      queryClient.query(getGetClusterSuspenseQueryOptions(project.environment.clusterId)),
      queryClient.query(nodesQuery()),
    ])
  },
  component: ProjectOverview,
})

function ProjectOverview() {
  const { projectId } = Route.useParams()
  const live = useLiveUpdates()
  const { data: project } = useSuspenseQuery({ ...projectQuery(projectId), ...live })
  const env = project.environment
  const { data: cluster } = useSuspenseQuery({ ...getGetClusterSuspenseQueryOptions(env.clusterId), select: successData })
  const { data: nodes } = useSuspenseQuery({ ...nodesQuery(), ...live, select: (all) => all.filter((n) => n.node.clusterId === env.clusterId) })
  const state = projectState(project)
  const without = withoutUserNamespaces(nodes)

  return (
    <PageBody>
      <div className="flex flex-col gap-6">
        {state ? (
          <section aria-label="State" className="flex flex-col gap-1 text-sm">
            <StateBadge state={state} />
            {state.detail ? <p className="text-muted-foreground">{state.detail}</p> : null}
          </section>
        ) : null}
        {project.description ? <p className="text-sm text-pretty">{project.description}</p> : null}
        <section aria-labelledby="environment-heading" className="flex flex-col gap-3">
          <h2 id="environment-heading" className="text-sm font-medium">
            Where it runs
          </h2>
          <Facts
            facts={[
              {
                term: 'Cluster',
                value: (
                  <Link to="/clusters/$clusterId" params={{ clusterId: env.clusterId }} className={textLink(true)}>
                    {env.clusterName}
                  </Link>
                ),
              },
              { term: 'Namespace', value: <span className="font-mono text-xs wrap-anywhere">{env.namespace}</span> },
              { term: 'Network isolation', value: networkIsolation(cluster) },
              { term: 'Root in a container', value: rootInContainer(nodes, without) },
              {
                term: 'Created',
                value: (
                  <>
                    <time dateTime={project.createdAt}>{dayFormat.format(new Date(project.createdAt))}</time>
                    {project.createdBy ? ` by ${project.createdBy}` : null}
                  </>
                ),
              },
            ]}
          />
          {cluster.cni === 'flannel' ? (
            <p className="text-sm text-pretty text-muted-foreground">
              Flannel doesn't apply network policies, so Pods in other namespaces can reach this project's.
            </p>
          ) : null}
          {without.length > 0 ? (
            <p className="text-sm text-pretty text-muted-foreground">
              {nameList(without)} can't run containers in user namespaces of their own, which take Linux 6.3 or later
              and containerd 2.0 or CRI-O 1.25 or later, so no node of {env.clusterName} does.
            </p>
          ) : null}
        </section>
        <Empty className="border border-dashed">
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <LayersIcon aria-hidden="true" />
            </EmptyMedia>
            <EmptyTitle>
              <h2>No services yet</h2>
            </EmptyTitle>
            <EmptyDescription>
              Services you deploy to {project.name} run in its namespace on {env.clusterName}.
            </EmptyDescription>
          </EmptyHeader>
        </Empty>
      </div>
    </PageBody>
  )
}

// Whether other namespaces' Pods can reach the project's: its namespace's policy lets in only its own, where the
// cluster's network add-on applies policies
const networkIsolation = (cluster: Cluster) => (cluster.cni === 'cilium' ? 'Enforced by Cilium' : 'Not enforced by Flannel')

// The nodes that can't run containers in user namespaces of their own, as Velrod last read them
const withoutUserNamespaces = (nodes: NodeSummary[]) =>
  nodes.filter((n) => n.health.kubernetes && !n.health.kubernetes.userNamespaces).map((n) => n.node.name)

// Whether root in a container is root on its node: containers get user namespaces of their own only when every node of
// the cluster can run them
function rootInContainer(nodes: NodeSummary[], without: string[]) {
  if (!nodes.some((n) => n.health.kubernetes)) return 'Not read yet'
  return without.length === 0 ? "Isn't root on the node" : 'Is root on the node'
}
