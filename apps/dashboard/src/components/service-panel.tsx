import { useQuery, useSuspenseQuery } from '@tanstack/react-query'
import { Link, useNavigate } from '@tanstack/react-router'
import { useState } from 'react'
import type { MetricsRange, NodeSummary, Project, Service } from '@/api/api.gen'
import { AppLogs } from '@/components/app-logs'
import { DockedPanel } from '@/components/docked-panel'
import { Deploy } from '@/components/operate'
import { RangePicker } from '@/components/range-picker'
import { ServiceIcon } from '@/components/service-icon'
import { ServiceOverview } from '@/components/service-overview'
import { ServiceReleases } from '@/components/service-releases'
import { ServiceSettingsForm } from '@/components/service-settings'
import { ServiceUsage } from '@/components/service-usage'
import { ServiceVariables } from '@/components/service-variables'
import { StateBadge } from '@/components/state-badge'
import { useAllowed } from '@/hooks/use-allowed'
import { useLiveUpdates, workloadMetricsQuery } from '@/lib/metrics'
import { serviceState, serviceTabs, servicesQuery, type ProjectSearch, type ServiceTab } from '@/lib/services'
import { tabClass } from '@/lib/styles'

const tabLabels: Record<ServiceTab, string> = {
  overview: 'Overview',
  releases: 'Releases',
  metrics: 'Metrics',
  logs: 'Logs',
  variables: 'Variables',
  settings: 'Settings',
}

// What closing the panel drops from the URL: everything about the service it showed
const closed = (prev: ProjectSearch): ProjectSearch => ({ ...prev, service: undefined, tab: undefined, release: undefined, filter: undefined, wrap: undefined })

/**
 * One service, docked beside the canvas. Its tabs are links, so each is a URL to share. Closing it returns focus to the
 * service's card.
 */
export function ServicePanel({
  project,
  service,
  serviceId,
  tab,
  search,
  nodes,
}: {
  project: Project
  // Missing when the URL names a service the project doesn't have, as one deleted since
  service?: Service
  serviceId: string
  tab: ServiceTab
  search: ProjectSearch
  nodes: NodeSummary[]
}) {
  const navigate = useNavigate()
  // Settings are only for those who may change them, whoever a link to them reaches
  const canDeploy = useAllowed('deploy')
  const shown = tab === 'settings' && !canDeploy ? 'overview' : tab

  const close = () => {
    void navigate({ to: '/projects/$projectId', params: { projectId: project.id }, search: closed, replace: false }).then(() =>
      document.querySelector<HTMLElement>(`[data-service-link="${CSS.escape(serviceId)}"]`)?.focus(),
    )
  }

  return (
    <DockedPanel
      title={service?.name ?? 'Service not found'}
      subject={serviceId}
      icon={service ? <ServiceIcon service={service} className="mt-0.5 size-5 shrink-0 text-muted-foreground" /> : null}
      detail={
        service ? (
          <span className="text-sm">
            <StateBadge state={serviceState(service)} />
          </span>
        ) : null
      }
      onClose={close}
      className="lg:w-[min(40rem,55%)]"
      nav={
        service ? (
          <nav aria-label={`${service.name}'s sections`} className="border-b px-1">
            {/* Wider than a phone, so it scrolls, fading at each edge with more beyond, as the guide's tabs do */}
            <ul className="scroll-fade-x flex scroll-px-10 overflow-x-auto supports-[animation-timeline:scroll()]:[scrollbar-width:none]">
              {serviceTabs.map((t) => {
                const link = (
                  <li key={t} className="shrink-0">
                    <Link
                      to="/projects/$projectId"
                      params={{ projectId: project.id }}
                      search={(prev) => ({ ...prev, tab: t === 'overview' ? undefined : t, release: undefined })}
                      // Exactly: Overview's search is part of every other tab's, which would mark it current too
                      activeOptions={{ exact: true }}
                      aria-current={t === shown ? 'page' : undefined}
                      className={tabClass}
                    >
                      {tabLabels[t]}
                    </Link>
                  </li>
                )
                return t === 'settings' ? <Deploy key={t}>{link}</Deploy> : link
              })}
            </ul>
          </nav>
        ) : null
      }
    >
      {/* Each service's own, so nothing typed or revealed for one is there for the next */}
      <div key={serviceId} className="flex flex-1 flex-col">
        {!service ? (
          <p className="px-4 py-3 text-sm">The project has no such service. It may have been deleted.</p>
        ) : shown === 'releases' ? (
          <ServiceReleases service={service} search={search} />
        ) : shown === 'metrics' ? (
          <ServiceMetrics project={project} service={service} />
        ) : shown === 'logs' ? (
          <ServiceLogs project={project} service={service} />
        ) : shown === 'variables' ? (
          <ServiceVariables service={service} />
        ) : shown === 'settings' ? (
          <ServiceSettingsForm project={project} service={service} />
        ) : (
          <ServiceOverview project={project} service={service} nodes={nodes} />
        )}
      </div>
    </DockedPanel>
  )
}

// What the service's replicas used, over a range of its own
function ServiceMetrics({ project, service }: { project: Project; service: Service }) {
  const [range, setRange] = useState<MetricsRange>('1h')
  const metrics = useQuery({ ...workloadMetricsQuery(project.environment.clusterId, range), ...useLiveUpdates() })
  return (
    <div className="@container flex flex-col gap-4 px-4 py-3">
      <RangePicker value={range} onChange={setRange} />
      {metrics.isError ? (
        <p className="text-sm text-muted-foreground">Velrod couldn't load the readings. It tries again in a few seconds.</p>
      ) : null}
      <ServiceUsage service={service} namespace={project.environment.namespace} metrics={metrics.data} />
    </div>
  )
}

// What the service's replicas print, live, in the panel's height
function ServiceLogs({ project, service }: { project: Project; service: Service }) {
  const { data: services } = useSuspenseQuery(servicesQuery(project.id))
  return (
    <div className="flex h-[calc(100dvh-11rem)] min-h-80 flex-col">
      <AppLogs projectId={project.id} services={services} service={service.id} label={`${service.name}'s logs`} />
    </div>
  )
}
