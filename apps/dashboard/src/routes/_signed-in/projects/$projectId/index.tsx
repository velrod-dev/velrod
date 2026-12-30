import { useSuspenseQuery } from '@tanstack/react-query'
import { createFileRoute } from '@tanstack/react-router'
import { useState } from 'react'
import { getGetClusterSuspenseQueryOptions, type Project, type Service } from '@/api/api.gen'
import { AddServicePanel } from '@/components/add-service'
import { Notice } from '@/components/notice'
import { ServiceCanvas } from '@/components/service-canvas'
import { ServicePanel } from '@/components/service-panel'
import { StagedBar, StagedChangesProvider } from '@/components/staged-changes'
import { StateBadge } from '@/components/state-badge'
import { useAllowed } from '@/hooks/use-allowed'
import { useMediaQuery } from '@/hooks/use-media-query'
import { useNotice } from '@/hooks/use-notice'
import { useRefreshServices } from '@/hooks/use-refresh-services'
import { nodesQuery, useLiveUpdates } from '@/lib/metrics'
import { projectQuery, projectState } from '@/lib/projects'
import { serviceBusy, servicesQuery, validateProjectSearch } from '@/lib/services'
import { databasesQuery } from '@/lib/templates'
import { cn } from '@/lib/utils'

// The project's home: its services on a canvas, with the open one or a new one docked beside them
export const Route = createFileRoute('/_signed-in/projects/$projectId/')({
  staticData: { fill: true },
  validateSearch: validateProjectSearch,
  loader: async ({ context: { queryClient }, params: { projectId } }) => {
    const project = await queryClient.query(projectQuery(projectId))
    await Promise.all([
      queryClient.query(getGetClusterSuspenseQueryOptions(project.environment.clusterId)),
      queryClient.query(nodesQuery()),
      queryClient.query(servicesQuery(projectId)),
      queryClient.query(databasesQuery()),
    ])
  },
  component: ProjectPage,
})

function ProjectPage() {
  const { projectId } = Route.useParams()
  const search = Route.useSearch()
  const live = useLiveUpdates()
  const canDeploy = useAllowed('deploy')
  // The service added last here, which the canvas brings into view as its card lands
  const [added, setAdded] = useState<string>()
  const { data: project } = useSuspenseQuery({ ...projectQuery(projectId), ...live })
  // Sooner while Velrod deploys or deletes one
  const { data: services } = useSuspenseQuery({
    ...servicesQuery(projectId),
    ...useLiveUpdates((list: Service[]) => list.some(serviceBusy)),
  })
  const refresh = useRefreshServices(projectId)
  const [notice, setNotice] = useNotice(services.some(serviceBusy))
  const { data: nodes } = useSuspenseQuery({
    ...nodesQuery(),
    ...live,
    select: (all) => all.filter((n) => n.node.clusterId === project.environment.clusterId),
  })

  const announceAdded = (s: Service) => {
    setAdded(s.id)
    setNotice(`Added ${s.name}. It runs once you deploy the changes.`)
  }

  const panel = search.service ? (
    <ServicePanel
      project={project}
      service={services.find((s) => s.id === search.service)}
      serviceId={search.service}
      tab={search.tab ?? 'overview'}
      search={search}
      nodes={nodes}
    />
  ) : search.add && canDeploy ? (
    <AddServicePanel
      project={project}
      nodes={nodes}
      from={search.add}
      tab={search.tab ?? 'settings'}
      onAdded={announceAdded}
    />
  ) : null

  // Where there's no room for both, the panel covers the canvas
  const covered = useMediaQuery('(width < 64rem)') && panel !== null

  // What floats over the canvas: the project's state, notices and changes waiting to deploy
  const status = (
    <>
      <ProjectStatus project={project} />
      <Notice message={notice} />
      <StagedBar />
    </>
  )

  return (
    <StagedChangesProvider project={project} services={services} onNotice={setNotice}>
      {/* The services and the open one sit side by side where there's room */}
      <div className="relative flex min-h-0 flex-1">
        {/* Covered, it's out of reach but keeps its size, which the canvas places its cards by */}
        <div inert={covered} className={cn('flex min-w-0 flex-1 flex-col', covered && 'absolute inset-0')}>
          <ServiceCanvas
            project={project}
            services={services}
            open={search.service}
            added={added}
            canDeploy={canDeploy}
            onNotice={setNotice}
            onAdded={(s) => {
              void refresh()
              announceAdded(s)
              document.getElementById('services-heading')?.focus()
            }}
          >
            {/* Each floats on the canvas as a card of its own */}
            <div className="flex w-[min(44rem,100%)] flex-col gap-2 empty:hidden *:rounded-lg *:bg-background *:shadow-md [&>p:not(:empty)]:px-3 [&>p:not(:empty)]:py-2">
              {status}
            </div>
          </ServiceCanvas>
        </div>
        {panel}
      </div>
    </StagedChangesProvider>
  )
}

// Being deleted, or failing to be, which the project's page says first
function ProjectStatus({ project }: { project: Project }) {
  const state = projectState(project)
  if (!state) return null
  return (
    <section aria-label="State" className="flex flex-col gap-1 px-3 py-2 text-sm">
      <StateBadge state={state} />
      {state.detail ? <p className="text-muted-foreground">{state.detail}</p> : null}
    </section>
  )
}
