import { useSuspenseQuery } from '@tanstack/react-query'
import { Link, useNavigate } from '@tanstack/react-router'
import { BanIcon, RotateCcwIcon } from 'lucide-react'
import { useRef, useState } from 'react'
import { useDeleteRelease, type Project, type Release, type Service } from '@/api/api.gen'
import { ConfirmDialog, type ConfirmDialogHandle } from '@/components/confirm-dialog'
import { FormErrors } from '@/components/form-field'
import { Notice } from '@/components/notice'
import { Deploy } from '@/components/operate'
import { RowMenu } from '@/components/row-menu'
import { useServiceActions } from '@/components/service-actions'
import { StateBadge } from '@/components/state-badge'
import { Button } from '@/components/ui/button'
import { useAllowed } from '@/hooks/use-allowed'
import { useCancelDeploy, useDeployRelease } from '@/hooks/use-deploys'
import { useRefreshServices } from '@/hooks/use-refresh-services'
import { ago, finishedFormat } from '@/lib/format'
import { useLiveUpdates } from '@/lib/metrics'
import { releaseOver, releasesKept, releaseState, releasesQuery, replicasText, shortImage, stopped, type ProjectSearch } from '@/lib/services'
import { formatCpu, formatMemory } from '@/lib/sizes'
import { textLink } from '@/lib/styles'

/**
 * The service's releases, newest first: the one that's live, any on its way, and those before, each to go back to, with its
 * settings and the very image it had, or to delete. What each deploy logged is on the Logs tab.
 */
export function ServiceReleases({ project, service }: { project: Project; service: Service }) {
  const live = useLiveUpdates((list: Release[]) => list.some((r) => !releaseOver(r)))
  const { data: releases } = useSuspenseQuery({ ...releasesQuery(service.id), ...live })
  const [notice, setNotice] = useState('')
  const listRef = useRef<HTMLOListElement>(null)
  const { restart } = useServiceActions(project, useAllowed('deploy'), setNotice)
  const coming = releases.find((r) => !releaseOver(r))
  return (
    <div className="flex flex-col gap-3 px-4 py-4">
      <Notice message={notice} />
      {releases.length === 0 ? (
        <p className="text-sm text-muted-foreground">No releases yet. Deploying its changes makes the first.</p>
      ) : (
        <>
          <ol ref={listRef} tabIndex={-1} aria-label="Releases" className="flex flex-col rounded-lg border outline-none">
            {releases.map((r) => (
              <ReleaseRow
                key={r.id}
                release={r}
                service={service}
                coming={coming}
                only={releases.length === 1}
                onRestart={() => restart(service)}
                onNotice={setNotice}
                // Its row goes, and its menu with it
                onDeleted={() => {
                  setNotice(`Deleted v${r.number}.`)
                  listRef.current?.focus()
                }}
              />
            ))}
          </ol>
          <p className="text-sm text-muted-foreground">Velrod keeps the last {releasesKept} releases that went live.</p>
        </>
      )}
    </div>
  )
}

// A release: its number, how it went, who asked for it when, and what it runs, then what can be done with it
function ReleaseRow({
  release: r,
  service,
  coming,
  only,
  onRestart,
  onNotice,
  onDeleted,
}: {
  release: Release
  service: Service
  // The one on its way, until which nothing restarts, and none is deleted
  coming?: Release
  // Whether it's the service's only one
  only: boolean
  onRestart: () => void
  onNotice: (message: string) => void
  onDeleted: () => void
}) {
  const navigate = useNavigate()
  const refresh = useRefreshServices(service.projectId)
  const deploy = useDeployRelease(service.projectId, { onDone: onNotice })
  const cancel = useCancelDeploy(service.projectId, { onDone: onNotice })
  const remove = useDeleteRelease()
  const canDeploy = useAllowed('deploy') && !service.deleting
  const backRef = useRef<ConfirmDialogHandle>(null)
  const deleteRef = useRef<ConfirmDialogHandle>(null)
  const state = releaseState(r)
  const live = r.status === 'live'
  // One that got as far as reading its image can run again, and is gone back to if it ran before
  const again = canDeploy && r.image && !live && releaseOver(r)
  const ran = r.status === 'replaced'
  const { settings } = r
  const busy = coming && `v${coming.number} is deploying`
  const toLog = (prev: ProjectSearch): ProjectSearch => ({ ...prev, tab: 'logs', release: r.id })
  return (
    <li className="flex flex-col gap-1.5 border-b px-3 py-3 text-sm last:border-b-0">
      <div className="flex items-start gap-3">
        <div className="flex min-w-0 flex-1 flex-col gap-1">
          <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
            <span className="font-medium tabular-nums">v{r.number}</span>
            <StateBadge state={state} />
            <span className="text-muted-foreground">
              <time dateTime={r.createdAt} title={finishedFormat.format(new Date(r.createdAt))}>
                {ago(r.createdAt)}
              </time>
              {r.requestedBy ? ` by ${r.requestedBy}` : null}
              {r.redeployOf ? `, v${r.redeployOf} again` : null}
            </span>
          </div>
          <p className="text-muted-foreground wrap-anywhere">
            <span className="font-mono text-xs">{shortImage(settings.image)}</span>, {replicasText(settings.replicas)} of {formatCpu(settings.cpu)} and{' '}
            {formatMemory(settings.memory)}
          </p>
        </div>
        {!releaseOver(r) && !r.cancelledBy ? (
          <Deploy>
            <Button size="sm" variant="outline" className="aria-disabled:opacity-50" aria-disabled={cancel.pending} onClick={() => cancel.start(service, r)}>
              <BanIcon aria-hidden="true" />
              {cancel.pending ? 'Cancelling…' : `Cancel v${r.number}`}
            </Button>
          </Deploy>
        ) : null}
        {again ? (
          <Button size="sm" variant="outline" onClick={() => backRef.current?.open()}>
            <RotateCcwIcon aria-hidden="true" />
            {ran ? 'Roll back' : 'Redeploy'}
            <span className="sr-only"> {ran ? `to v${r.number}` : `v${r.number}`}</span>
          </Button>
        ) : null}
        <RowMenu
          name={`v${r.number}`}
          items={[
            {
              label: 'Logs',
              run: () => void navigate({ to: '/projects/$projectId', params: { projectId: service.projectId }, search: toLog }),
            },
            ...(live && canDeploy
              ? [
                  // What's staged goes out with the project's other changes, so with any, this release goes again as it is. With
                  // none, its image's tag is read again, for a newer one
                  { label: 'Redeploy', run: () => deploy.start(service, service.staged ? r : undefined) },
                  { label: 'Restart', run: onRestart, unavailable: busy ?? (stopped(service) ? 'Stopped' : undefined) },
                ]
              : []),
            ...(canDeploy
              ? [{ label: 'Delete…', dialogRef: deleteRef, destructive: true, unavailable: live ? 'Live' : (busy ?? (only ? 'Only release' : undefined)) }]
              : []),
          ]}
        />
      </div>
      {state.detail && (r.status === 'failed' || r.status === 'cancelled' || r.cancelledBy) ? (
        <p className="text-pretty wrap-anywhere">
          {state.detail}{' '}
          {r.status === 'failed' ? (
            <Link to="/projects/$projectId" params={{ projectId: service.projectId }} search={toLog} className={textLink(true)}>
              See v{r.number}'s logs
            </Link>
          ) : null}
        </p>
      ) : null}
      {live && deploy.error ? <FormErrors title="Couldn't deploy it" errors={[deploy.error]} /> : null}
      {cancel.error ? <FormErrors title={`Couldn't cancel v${r.number}`} errors={[cancel.error]} /> : null}
      <ConfirmDialog
        ref={backRef}
        title={ran ? `Roll back to v${r.number}?` : `Redeploy v${r.number}?`}
        intro={`Deploys v${r.number}'s image, settings and variables as a new release. Volumes keep their data.`}
        confirm={ran ? `Roll back to v${r.number}` : `Redeploy v${r.number}`}
        errorTitle="It wasn't deployed."
        onConfirm={() => deploy.deploy(service, r)}
      />
      <ConfirmDialog
        ref={deleteRef}
        title={`Delete v${r.number}?`}
        intro={`Deletes its deploy log too. You can't roll back to it after.`}
        confirm={`Delete v${r.number}`}
        pendingLabel="Deleting…"
        destructive
        errorTitle="It wasn't deleted."
        onConfirm={() => remove.mutateAsync({ releaseId: r.id })}
        onDone={() => {
          refresh(service.id)
          onDeleted()
        }}
      />
    </li>
  )
}
