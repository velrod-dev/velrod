import { useSuspenseQuery } from '@tanstack/react-query'
import { Link, createFileRoute } from '@tanstack/react-router'
import { LayersIcon, PlusIcon } from 'lucide-react'
import { Suspense, useState } from 'react'
import { getGetClusterSuspenseQueryOptions, type Cluster, type NodeSummary, type Project, type Service } from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { Notice } from '@/components/notice'
import { Deploy } from '@/components/operate'
import { PageBody } from '@/components/page-body'
import { ServiceList } from '@/components/service-list'
import { ServicePanel } from '@/components/service-panel'
import { StagedChanges } from '@/components/staged-changes'
import { StateBadge } from '@/components/state-badge'
import { Facts } from '@/components/status'
import { buttonVariants } from '@/components/ui/button'
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from '@/components/ui/empty'
import { dayFormat, nameList } from '@/lib/format'
import { nodesQuery, useLiveUpdates } from '@/lib/metrics'
import { projectQuery, projectState } from '@/lib/projects'
import { runningCount, serviceBusy, servicesQuery, validateProjectSearch } from '@/lib/services'
import { textLink } from '@/lib/styles'
import { cn } from '@/lib/utils'

// A project's services, with the one open beside them, then where it runs and how its namespace keeps them apart
export const Route = createFileRoute('/_signed-in/projects/$projectId/')({
  staticData: { fill: true, live: true },
  validateSearch: validateProjectSearch,
  loader: async ({ context: { queryClient }, params: { projectId } }) => {
    const project = await queryClient.query(projectQuery(projectId))
    await Promise.all([
      queryClient.query(getGetClusterSuspenseQueryOptions(project.environment.clusterId)),
      queryClient.query(nodesQuery()),
      queryClient.query(servicesQuery(projectId)),
    ])
  },
  component: ProjectPage,
})

function ProjectPage() {
  const { projectId } = Route.useParams()
  const search = Route.useSearch()
  const live = useLiveUpdates()
  const { data: project } = useSuspenseQuery({ ...projectQuery(projectId), ...live })
  // Sooner while Velrod deploys or deletes one
  const { data: services } = useSuspenseQuery({
    ...servicesQuery(projectId),
    ...useLiveUpdates((list: Service[]) => list.some(serviceBusy)),
  })
  const { data: nodes } = useSuspenseQuery({
    ...nodesQuery(),
    ...live,
    select: (all) => all.filter((n) => n.node.clusterId === project.environment.clusterId),
  })
  const open = search.service

  return (
    // The list and the open service scroll apart, side by side where there's room; on a phone the service takes it
    <div className="flex min-h-0 flex-1">
      <div className={cn('min-w-0 flex-1 overflow-y-auto', open && 'max-lg:hidden')}>
        <PageBody>
          <ProjectServices project={project} services={services} open={open} nodes={nodes} />
        </PageBody>
      </div>
      {open ? (
        <Suspense>
          <ServicePanel
            project={project}
            service={services.find((s) => s.id === open)}
            serviceId={open}
            tab={search.tab ?? 'overview'}
            search={search}
            nodes={nodes}
          />
        </Suspense>
      ) : null}
    </div>
  )
}

function ProjectServices({
  project,
  services,
  open,
  nodes,
}: {
  project: Project
  services: Service[]
  open?: string
  nodes: NodeSummary[]
}) {
  const env = project.environment
  const { data: cluster } = useSuspenseQuery({ ...getGetClusterSuspenseQueryOptions(env.clusterId), select: successData })
  const state = projectState(project)
  const without = withoutUserNamespaces(nodes)
  const [notice, setNotice] = useState('')

  return (
    <div className="flex flex-col gap-6">
      <Notice message={notice} />
      {state ? (
          <section aria-label="State" className="flex flex-col gap-1 text-sm">
            <StateBadge state={state} />
            {state.detail ? <p className="text-muted-foreground">{state.detail}</p> : null}
          </section>
        ) : null}
      {project.description ? <p className="text-sm text-pretty">{project.description}</p> : null}
      <StagedChanges projectId={project.id} services={services} onDeployed={setNotice} />
      <section aria-labelledby="services-heading" className="flex flex-col gap-3">
        <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2">
          <div className="flex flex-col gap-0.5">
            {/* Focusable from script: what moves focus after deploying changes or deleting a service lands here */}
            <h2 id="services-heading" tabIndex={-1} className="text-sm font-medium outline-none">
              Services
            </h2>
            {services.length > 0 ? <p className="text-sm text-muted-foreground">{runningCount(services).text}</p> : null}
          </div>
          {services.length > 0 && !project.deleting ? (
            <Deploy>
              <Link
                to="/projects/$projectId/services/new"
                params={{ projectId: project.id }}
                className={buttonVariants({ variant: 'outline' })}
              >
                <PlusIcon aria-hidden="true" />
                Add service
              </Link>
            </Deploy>
          ) : null}
        </div>
        {services.length > 0 ? (
          <ServiceList projectId={project.id} projectName={project.name} services={services} open={open} />
        ) : (
          <NoServices project={project} />
        )}
      </section>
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
    </div>
  )
}

// No services yet: what they are, and Add service for someone who may deploy
function NoServices({ project }: { project: Project }) {
  const env = project.environment
  return (
    <Empty className="border border-dashed">
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <LayersIcon aria-hidden="true" />
        </EmptyMedia>
        <EmptyTitle>
          <h3>No services yet</h3>
        </EmptyTitle>
        <EmptyDescription>
          A service runs an image, such as nginx or your own app's, in {project.name}'s namespace on {env.clusterName},
          where the project's other services reach it by name.
        </EmptyDescription>
      </EmptyHeader>
      {project.deleting ? null : (
        <Deploy>
          <EmptyContent>
            <Link to="/projects/$projectId/services/new" params={{ projectId: project.id }} className={buttonVariants()}>
              <PlusIcon aria-hidden="true" />
              Add service
            </Link>
          </EmptyContent>
        </Deploy>
      )}
    </Empty>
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
