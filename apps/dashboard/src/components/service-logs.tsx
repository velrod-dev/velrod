import { useSuspenseQuery } from '@tanstack/react-query'
import { useNavigate } from '@tanstack/react-router'
import { useId } from 'react'
import { getStreamReleaseLogsUrl, type Project, type Release, type ReleaseStatus, type Service } from '@/api/api.gen'
import { AppLogs } from '@/components/app-logs'
import { LogPanel } from '@/components/log-panel'
import { NativeSelect, NativeSelectOptGroup, NativeSelectOption } from '@/components/ui/native-select'
import { useRefreshServices } from '@/hooks/use-refresh-services'
import { useRunLog, type RunStatus } from '@/hooks/use-run-log'
import { ago } from '@/lib/format'
import { useLiveUpdates } from '@/lib/metrics'
import { releaseEnds, releaseOver, releasesQuery, releaseState, servicesQuery, type ProjectSearch } from '@/lib/services'

// What the log's empty state says, as a check's or a setup's would
const runStatus: Record<ReleaseStatus, RunStatus> = {
  queued: 'queued',
  deploying: 'running',
  live: 'done',
  failed: 'failed',
  cancelled: 'done',
  superseded: 'done',
  replaced: 'done',
}

/** Every log of the service, in the panel's height: what its replicas print, live, or what the deploy of a release did. */
export function ServiceLogs({ project, service, search }: { project: Project; service: Service; search: ProjectSearch }) {
  const id = useId()
  const navigate = useNavigate()
  const { data: services } = useSuspenseQuery(servicesQuery(project.id))
  const { data: releases } = useSuspenseQuery({
    ...releasesQuery(service.id),
    ...useLiveUpdates((list: Release[]) => list.some((r) => !releaseOver(r))),
  })
  const release = releases.find((r) => r.id === search.release)
  return (
    <div className="flex h-[calc(100dvh-11rem)] min-h-96 flex-col">
      <div className="flex flex-wrap items-center gap-2 border-b px-4 py-2 text-sm">
        <label htmlFor={`${id}-log`} className="text-muted-foreground">
          Show
        </label>
        <NativeSelect
          id={`${id}-log`}
          value={release?.id ?? ''}
          onChange={(e) => {
            const picked = e.currentTarget.value || undefined
            void navigate({
              to: '/projects/$projectId',
              params: { projectId: project.id },
              // Its filter is the last log's
              search: (prev: ProjectSearch) => ({ ...prev, release: picked, filter: undefined }),
            })
          }}
        >
          <NativeSelectOption value="">What its replicas print</NativeSelectOption>
          {releases.length > 0 ? (
            <NativeSelectOptGroup label="Deploys">
              {releases.map((r) => (
                <NativeSelectOption key={r.id} value={r.id}>
                  v{r.number}'s deploy, {releaseState(r).label.toLowerCase()}, {ago(r.createdAt)}
                </NativeSelectOption>
              ))}
            </NativeSelectOptGroup>
          ) : null}
        </NativeSelect>
      </div>
      {release ? (
        <DeployLog key={release.id} release={release} service={service} search={search} />
      ) : (
        <AppLogs projectId={project.id} services={services} service={service.id} label={`${service.name}'s logs`} />
      )}
    </div>
  )
}

// A release's deploy log, followed while it deploys, which refreshes the service as it ends
function DeployLog({ release, service, search }: { release: Release; service: Service; search: ProjectSearch }) {
  const refresh = useRefreshServices(service.projectId)
  const log = useRunLog<ReleaseStatus, ReleaseStatus>(getStreamReleaseLogsUrl(release.id), () => refresh(service.id), releaseEnds)
  return (
    <LogPanel
      names={new Map()}
      search={search}
      lines={log.lines}
      connection={log.connection}
      status={runStatus[log.status ?? release.status]}
      start={release.startedAt ?? release.createdAt}
      label={`v${release.number}'s deploy log`}
      what="deploy"
      fileName={`${service.hostname}-v${release.number}.log`}
    />
  )
}
