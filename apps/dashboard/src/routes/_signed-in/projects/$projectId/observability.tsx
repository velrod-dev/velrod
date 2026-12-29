import { useQuery, useSuspenseQuery } from '@tanstack/react-query'
import { Link, createFileRoute } from '@tanstack/react-router'
import type { MetricsRange } from '@/api/api.gen'
import { RangePicker } from '@/components/range-picker'
import { ServiceIcon } from '@/components/service-icon'
import { ServiceUsage } from '@/components/service-usage'
import { StateBadge } from '@/components/state-badge'
import { isMetricsRange, metricsRanges, useLiveUpdates, workloadMetricsQuery } from '@/lib/metrics'
import { projectQuery } from '@/lib/projects'
import { restartsOf, serviceState, servicesQuery } from '@/lib/services'
import { textLink } from '@/lib/styles'
import { cn } from '@/lib/utils'

// What each of the project's services used over a range, with how its replicas are, one section a service
export const Route = createFileRoute('/_signed-in/projects/$projectId/observability')({
  validateSearch: (search: Record<string, unknown>): { range?: MetricsRange } => ({
    range: isMetricsRange(search.range) ? search.range : undefined,
  }),
  loaderDeps: ({ search }) => ({ range: search.range ?? '1h' }),
  loader: async ({ context: { queryClient }, params: { projectId }, deps: { range } }) => {
    const project = await queryClient.query(projectQuery(projectId))
    await queryClient.query(servicesQuery(projectId))
    void queryClient.prefetchQuery(workloadMetricsQuery(project.environment.clusterId, range))
  },
  head: () => ({ meta: [{ title: 'Observability | Velrod' }] }),
  component: Observability,
})

function Observability() {
  const { projectId } = Route.useParams()
  const { range = '1h' } = Route.useSearch()
  const navigate = Route.useNavigate()
  const live = useLiveUpdates()
  const { data: project } = useSuspenseQuery({ ...projectQuery(projectId), ...live })
  const { data: services } = useSuspenseQuery({ ...servicesQuery(projectId), ...live })
  const metrics = useQuery({ ...workloadMetricsQuery(project.environment.clusterId, range), ...live })
  const loading = metrics.isPlaceholderData

  return (
    <div className="flex flex-col gap-6">
      <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2">
        <div className="flex flex-col gap-0.5">
          <h2 className="text-[0.9375rem] font-medium">Observability</h2>
          <p className="text-sm text-pretty text-muted-foreground">
            What each service's replicas used together, as Velrod reads each of them once a minute.
          </p>
        </div>
        <RangePicker value={range} ranges={metricsRanges} onChange={(r) => void navigate({ search: { range: r }, replace: true })} />
      </div>
      {metrics.isError ? (
        <p className="text-sm text-muted-foreground">Velrod couldn't load the readings. It tries again in a few seconds.</p>
      ) : null}
      {services.length === 0 ? (
        <p className="text-sm text-muted-foreground">
          {project.name} has no services yet.{' '}
          <Link to="/projects/$projectId" params={{ projectId }} className={textLink(true)}>
            Add one on the canvas
          </Link>
          .
        </p>
      ) : (
        <div aria-busy={loading} className={cn('flex flex-col gap-8 motion-safe:transition-opacity', loading && 'opacity-60')}>
          {services.map((s) => {
            const restarts = restartsOf(s)
            return (
              <section key={s.id} aria-labelledby={`usage-${s.id}`} className="@container flex flex-col gap-4 border-t pt-4">
                <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
                  <h3 id={`usage-${s.id}`} className="flex items-center gap-2 text-sm font-medium">
                    <ServiceIcon service={s} className="size-4 shrink-0 text-muted-foreground" />
                    <Link
                      to="/projects/$projectId"
                      params={{ projectId }}
                      search={{ service: s.id, tab: 'metrics' }}
                      className={textLink()}
                    >
                      {s.name}
                    </Link>
                  </h3>
                  <span className="text-sm">
                    <StateBadge state={serviceState(s)} />
                  </span>
                  {s.status ? (
                    <span className="text-sm text-muted-foreground tabular-nums">
                      {s.status.ready} of {s.status.desired} ready, {restarts === 1 ? '1 restart' : `${restarts} restarts`}
                    </span>
                  ) : null}
                </div>
                <ServiceUsage service={s} namespace={project.environment.namespace} metrics={metrics.data} heading="h4" />
              </section>
            )
          })}
        </div>
      )}
    </div>
  )
}
