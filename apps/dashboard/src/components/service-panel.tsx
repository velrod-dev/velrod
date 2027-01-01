import { useQuery } from '@tanstack/react-query'
import { useNavigate } from '@tanstack/react-router'
import { useState } from 'react'
import type { MetricsRange, NodeSummary, Project, Service } from '@/api/api.gen'
import { DockedPanel } from '@/components/docked-panel'
import { PanelTabs } from '@/components/panel-tabs'
import { RangePicker } from '@/components/range-picker'
import { ServiceIcon } from '@/components/service-icon'
import { ServiceLogs } from '@/components/service-logs'
import { ServiceOverview } from '@/components/service-overview'
import { ServiceReleases } from '@/components/service-releases'
import { ServiceSettingsForm } from '@/components/service-settings'
import { ServiceUsage } from '@/components/service-usage'
import { ServiceVariables } from '@/components/service-variables'
import { ServiceVolumes } from '@/components/service-volumes'
import { StagedLine } from '@/components/staged-changes'
import { StateBadge } from '@/components/state-badge'
import { useAllowed } from '@/hooks/use-allowed'
import { metricsRanges, useLiveUpdates, workloadMetricsQuery } from '@/lib/metrics'
import { serviceState, tabsOf, type ProjectSearch, type ServiceTab } from '@/lib/services'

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
  const tabs = service ? tabsOf(service) : undefined
  const shown = (tab === 'settings' && !canDeploy) || tabs?.includes(tab) === false ? 'overview' : tab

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
          <div className="flex flex-wrap items-center gap-x-4 gap-y-1.5">
            <span className="text-sm">
              {/* Its icon under the service's, and its words under the name */}
              <StateBadge state={serviceState(service)} className="gap-2 [&>svg]:mx-0.5" />
            </span>
            <StagedLine service={service} />
          </div>
        ) : null
      }
      onClose={close}
      nav={service ? <PanelTabs projectId={project.id} label={`${service.name}'s sections`} tabs={tabs} shown={shown} first="overview" /> : null}
    >
      {/* Each service's own, so nothing typed or revealed for one is there for the next */}
      <div key={serviceId} className="flex flex-1 flex-col">
        {!service ? (
          <p className="px-4 py-3 text-sm">The project has no such service. It may have been deleted.</p>
        ) : shown === 'releases' ? (
          <ServiceReleases project={project} service={service} />
        ) : shown === 'metrics' ? (
          <ServiceMetrics project={project} service={service} />
        ) : shown === 'logs' ? (
          <ServiceLogs project={project} service={service} search={search} />
        ) : shown === 'variables' ? (
          <ServiceVariables service={service} />
        ) : shown === 'volumes' ? (
          <ServiceVolumes project={project} service={service} />
        ) : shown === 'settings' ? (
          <ServiceSettingsForm project={project} service={service} nodes={nodes} />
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
      <RangePicker value={range} ranges={metricsRanges} onChange={setRange} />
      {metrics.isError ? (
        <p className="text-sm text-muted-foreground">Velrod couldn't load the readings. It tries again in a few seconds.</p>
      ) : null}
      <ServiceUsage service={service} namespace={project.environment.namespace} metrics={metrics.data} />
    </div>
  )
}
