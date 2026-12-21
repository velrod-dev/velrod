import { useSuspenseQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { getGetClusterSuspenseQueryOptions, type Cluster, type NodeSummary, type Project } from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { Facts } from '@/components/status'
import { dayFormat, nameList } from '@/lib/format'
import { nodesQuery, useLiveUpdates } from '@/lib/metrics'
import { textLink } from '@/lib/styles'

/** Where the project runs, and how its namespace keeps its services apart and their root from the node's. */
export function ProjectEnvironment({ project }: { project: Project }) {
  const env = project.environment
  const { data: cluster } = useSuspenseQuery({ ...getGetClusterSuspenseQueryOptions(env.clusterId), select: successData })
  const { data: nodes } = useSuspenseQuery({
    ...nodesQuery(),
    ...useLiveUpdates(),
    select: (all) => all.filter((n) => n.node.clusterId === env.clusterId),
  })
  const without = withoutUserNamespaces(nodes)
  return (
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
          {nameList(without)} can't run containers in user namespaces of their own, which take Linux 6.3 or later and
          containerd 2.0 or CRI-O 1.25 or later, so no node of {env.clusterName} does.
        </p>
      ) : null}
    </section>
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
