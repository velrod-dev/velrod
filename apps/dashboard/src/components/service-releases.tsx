import { useQueryClient, useSuspenseQuery } from '@tanstack/react-query'
import { Link, useNavigate } from '@tanstack/react-router'
import { BanIcon, RocketIcon } from 'lucide-react'
import { Suspense, useState } from 'react'
import {
  getGetServiceQueryKey,
  getListAllServicesQueryKey,
  getListReleasesQueryKey,
  getListServicesQueryKey,
  getListServiceEventsQueryKey,
  getStreamReleaseLogsUrl,
  useCancelRelease,
  useCreateRelease,
  type Release,
  type ReleaseStatus,
  type Service,
} from '@/api/api.gen'
import { FormErrors } from '@/components/form-field'
import { LogPanel } from '@/components/log-panel'
import { Notice } from '@/components/notice'
import { Deploy } from '@/components/operate'
import { StateBadge } from '@/components/state-badge'
import { Button } from '@/components/ui/button'
import { useRunLog, type RunStatus } from '@/hooks/use-run-log'
import { ago, finishedFormat } from '@/lib/format'
import { useLiveUpdates } from '@/lib/metrics'
import { releaseEnds, releaseOver, releaseState, releasesQuery, type ProjectSearch } from '@/lib/services'
import { cn } from '@/lib/utils'
import { focusRing } from '@/lib/styles'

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

/**
 * The service's releases, newest first, with Deploy, and the log of the one picked, the newest unless one is: live
 * while it deploys. An earlier release can be deployed again, with its settings and the very image it had.
 */
export function ServiceReleases({ service, search }: { service: Service; search: ProjectSearch }) {
  const live = useLiveUpdates((list: Release[]) => list.some((r) => !releaseOver(r)))
  const { data: releases } = useSuspenseQuery({ ...releasesQuery(service.id), ...live })
  const shown = releases.find((r) => r.id === search.release) ?? releases[0]
  const [notice, setNotice] = useState('')

  return (
    <div className="flex flex-1 flex-col">
      <div className="flex flex-col gap-3 px-4 py-3">
        <Notice message={notice} />
        <Deploy>
          <DeployButton service={service} onDeployed={setNotice} />
        </Deploy>
        {releases.length === 0 ? (
          <p className="text-sm text-muted-foreground">No releases yet. Deploying makes the first.</p>
        ) : (
          <ol aria-label="Releases" className="flex max-h-72 flex-col overflow-y-auto overscroll-contain rounded-lg border">
            {releases.map((r) => (
              <ReleaseRow key={r.id} release={r} service={service} picked={r.id === shown?.id} onDeployed={setNotice} />
            ))}
          </ol>
        )}
      </div>
      {shown ? (
        <Suspense>
          <ReleaseLog key={shown.id} release={shown} service={service} search={search} />
        </Suspense>
      ) : null}
    </div>
  )
}

// Deploys the draft: its changes, or, with none, the same settings again, reading the tag again for a newer image
function DeployButton({ service, onDeployed }: { service: Service; onDeployed: (message: string) => void }) {
  const deploy = useDeployRelease(service, onDeployed)
  const label = service.staged ? 'Deploy changes' : 'Deploy again'
  return (
    <div className="flex flex-col gap-2">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
        {/* Not disabled while it's under way, which would drop focus: a second press waits instead */}
        <Button
          onClick={() => deploy.start()}
          aria-disabled={deploy.pending || service.deleting}
          className="aria-disabled:opacity-50"
        >
          <RocketIcon aria-hidden="true" />
          {deploy.pending ? 'Deploying…' : label}
        </Button>
        <p className="min-w-0 flex-1 text-sm text-pretty text-muted-foreground">
          {service.staged
            ? 'Its settings and variables as they are now.'
            : `Its settings as they are, with whatever ${service.settings.image} names now.`}
        </p>
      </div>
      {deploy.error ? <FormErrors title="Couldn't deploy it" errors={[deploy.error]} /> : null}
    </div>
  )
}

// Makes a release of the service, of its draft or of an earlier release, and shows its log
function useDeployRelease(service: Service, onDeployed: (message: string) => void) {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const create = useCreateRelease()
  return {
    pending: create.isPending,
    error: create.error?.message,
    start: (redeployOf?: Release) => {
      if (create.isPending || service.deleting) return
      create.mutate(
        { serviceId: service.id, data: { redeployOf: redeployOf?.id } },
        {
          onSuccess: (res) => {
            const release = res.data as Release
            for (const queryKey of [
              getListReleasesQueryKey(service.id),
              getGetServiceQueryKey(service.id),
              getListServicesQueryKey(service.projectId),
              getListAllServicesQueryKey(),
            ]) {
              void queryClient.invalidateQueries({ queryKey })
            }
            onDeployed(
              redeployOf
                ? `Deploying v${release.number}, with v${redeployOf.number}'s settings and image.`
                : `Deploying v${release.number}.`,
            )
            void navigate({ to: '.', search: (prev: ProjectSearch) => ({ ...prev, release: release.id }), replace: true })
          },
        },
      )
    },
  }
}

// A release in the list: its number, which shows its log, how it went, and who asked for it when
function ReleaseRow({
  release: r,
  service,
  picked,
  onDeployed,
}: {
  release: Release
  service: Service
  picked: boolean
  onDeployed: (message: string) => void
}) {
  const deploy = useDeployRelease(service, onDeployed)
  const cancel = useCancelThe(r, service, onDeployed)
  const state = releaseState(r)
  // An earlier release that got as far as reading its image can run again, as when rolling back to it
  const again = r.image && r.status !== 'live' && releaseOver(r)
  return (
    // The picked one's tint is the hover's, which its muted text keeps 4.5:1 on, with its number underlined
    <li className={cn('flex flex-col gap-1 border-b px-3 py-2 text-sm last:border-b-0', picked && 'bg-muted/40')}>
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
        <Link
          to="."
          search={(prev: ProjectSearch) => ({ ...prev, release: r.id })}
          aria-current={picked ? 'true' : undefined}
          className={cn(focusRing, 'rounded-sm font-medium tabular-nums underline-offset-4 hover:underline aria-[current=true]:underline')}
        >
          v{r.number}
          <span className="sr-only">, show its log</span>
        </Link>
        <StateBadge state={state} />
        <span className="text-muted-foreground">
          <time dateTime={r.createdAt} title={finishedFormat.format(new Date(r.createdAt))}>
            {ago(r.createdAt)}
          </time>
          {r.requestedBy ? ` by ${r.requestedBy}` : null}
          {r.redeployOf ? `, v${r.redeployOf} again` : null}
        </span>
        {again ? (
          <Deploy>
            <Button
              size="sm"
              variant="outline"
              className="ms-auto aria-disabled:opacity-50"
              aria-disabled={deploy.pending || service.deleting}
              onClick={() => deploy.start(r)}
            >
              Deploy v{r.number} again
            </Button>
          </Deploy>
        ) : null}
        {!releaseOver(r) && !r.cancelledBy ? (
          <Deploy>
            <Button
              size="sm"
              variant="outline"
              className="ms-auto aria-disabled:opacity-50"
              aria-disabled={cancel.pending}
              onClick={cancel.start}
            >
              <BanIcon aria-hidden="true" />
              {cancel.pending ? 'Cancelling…' : `Cancel v${r.number}`}
            </Button>
          </Deploy>
        ) : null}
      </div>
      {state.detail && (r.status === 'failed' || r.status === 'cancelled' || r.cancelledBy) ? (
        <p className="text-pretty text-muted-foreground">{state.detail}</p>
      ) : null}
      {deploy.error ? <FormErrors title={`Couldn't deploy v${r.number} again`} errors={[deploy.error]} /> : null}
      {cancel.error ? <FormErrors title={`Couldn't cancel v${r.number}`} errors={[cancel.error]} /> : null}
    </li>
  )
}

// Cancels a release on its way: one queued never runs, and one deploying stops at its next step
function useCancelThe(release: Release, service: Service, onDone: (message: string) => void) {
  const queryClient = useQueryClient()
  const cancel = useCancelRelease()
  return {
    pending: cancel.isPending,
    error: cancel.error?.message,
    start: () => {
      if (cancel.isPending) return
      cancel.mutate(
        { releaseId: release.id },
        {
          onSuccess: () => {
            for (const queryKey of [
              getListReleasesQueryKey(service.id),
              getGetServiceQueryKey(service.id),
              getListServicesQueryKey(service.projectId),
              getListAllServicesQueryKey(),
              getListServiceEventsQueryKey(service.id),
            ]) {
              void queryClient.invalidateQueries({ queryKey })
            }
            onDone(
              release.status === 'queued'
                ? `Cancelled v${release.number}.`
                : `Cancelling v${release.number}: it stops at its next step and goes back to what ran before.`,
            )
          },
        },
      )
    },
  }
}

// A release's deploy log, followed while it deploys, which refreshes the service as it ends
function ReleaseLog({ release, service, search }: { release: Release; service: Service; search: ProjectSearch }) {
  const queryClient = useQueryClient()
  const log = useRunLog<ReleaseStatus, ReleaseStatus>(
    getStreamReleaseLogsUrl(release.id),
    () => {
      for (const queryKey of [
        getListReleasesQueryKey(service.id),
        getListServicesQueryKey(service.projectId),
        getListAllServicesQueryKey(),
        getListServiceEventsQueryKey(service.id),
      ]) {
        void queryClient.invalidateQueries({ queryKey })
      }
    },
    releaseEnds,
  )
  return (
    <div className="flex min-h-80 flex-1 flex-col border-t">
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
    </div>
  )
}
