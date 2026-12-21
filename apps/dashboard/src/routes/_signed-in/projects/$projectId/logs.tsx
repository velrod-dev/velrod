import { useSuspenseQuery } from '@tanstack/react-query'
import { createFileRoute } from '@tanstack/react-router'
import { AppLogs } from '@/components/app-logs'
import { useLiveUpdates } from '@/lib/metrics'
import { projectQuery } from '@/lib/projects'
import { servicesQuery } from '@/lib/services'

// What the project's services print, live, filling the space beside the rail
export const Route = createFileRoute('/_signed-in/projects/$projectId/logs')({
  staticData: { fill: true },
  loader: async ({ context: { queryClient }, params: { projectId } }) => {
    await Promise.all([queryClient.query(projectQuery(projectId)), queryClient.query(servicesQuery(projectId))])
  },
  head: () => ({ meta: [{ title: 'Logs | Velrod' }] }),
  component: Logs,
})

function Logs() {
  const { projectId } = Route.useParams()
  const { data: project } = useSuspenseQuery(projectQuery(projectId))
  const { data: services } = useSuspenseQuery({ ...servicesQuery(projectId), ...useLiveUpdates() })
  return (
    <section aria-labelledby="logs-heading" className="flex min-h-0 flex-1 flex-col">
      <div className="flex flex-col gap-0.5 border-b px-4 pt-3 pb-2">
        <h2 id="logs-heading" className="text-[0.9375rem] font-medium">
          Logs
        </h2>
        <p className="text-sm text-pretty text-muted-foreground">
          What {project.name}'s services print, read from their replicas on {project.environment.clusterName}. Kubernetes
          keeps each container's current and previous runs.
        </p>
      </div>
      <AppLogs projectId={projectId} services={services} label={`${project.name}'s logs`} />
    </section>
  )
}
