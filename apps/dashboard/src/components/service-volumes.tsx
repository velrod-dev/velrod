import { useQuery } from '@tanstack/react-query'
import { useRef, useState } from 'react'
import type { Project, Service, Volume } from '@/api/api.gen'
import type { ConfirmDialogHandle } from '@/components/confirm-dialog'
import { Notice } from '@/components/notice'
import { RowMenu } from '@/components/row-menu'
import { AddVolume, DeleteVolume, GrowVolume, MountVolume, UnmountVolume } from '@/components/volume-dialogs'
import { useAllowed } from '@/hooks/use-allowed'
import { useRefreshServices } from '@/hooks/use-refresh-services'
import { ago } from '@/lib/format'
import { holds, mountsOf, mountsVolumes, volumeOptionsQuery, whereIs } from '@/lib/volumes'

const maxVolumes = 5

/** What the service keeps across its releases: where each volume is mounted, where its data is and how much, and changing that. */
export function ServiceVolumes({ project, service: s }: { project: Project; service: Service }) {
  const canDeploy = useAllowed('deploy') && !s.deleting
  const refresh = useRefreshServices(project.id)
  const [notice, setNotice] = useState('')
  const headingRef = useRef<HTMLHeadingElement>(null)
  const { volumes } = s
  const hints = [
    mountsVolumes(s) && 'One replica at a time can use a volume, so each deploy and restart stops the service for a few seconds.',
    volumes.length === 0 && 'None: what it writes is lost when a replica is replaced, as each deploy does.',
    canDeploy && volumes.length === 0 && 'Add a volume to keep it.',
    canDeploy && volumes.length >= maxVolumes && `${maxVolumes} volumes are the most a service can have.`,
  ].filter(Boolean)
  const changed = (message: string) => {
    setNotice(message)
    refresh(s.id)
  }
  return (
    <section aria-labelledby="volumes-heading" className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 id="volumes-heading" ref={headingRef} tabIndex={-1} className="text-sm font-medium outline-none">
          Volumes
        </h3>
        {canDeploy && volumes.length < maxVolumes ? <AddVolume service={s} onAdded={() => changed('Added a volume.')} /> : null}
      </div>
      <Notice message={notice} />
      {volumes.length > 0 ? (
        <ul className="flex flex-col rounded-lg border">
          {volumes.map((v) => (
            <VolumeRow
              key={v.id}
              volume={v}
              service={s}
              canChange={canDeploy}
              onChanged={changed}
              // Its row goes, and its menu with it
              onDeleted={() => {
                changed(`Deleting ${v.name}.`)
                headingRef.current?.focus()
              }}
            />
          ))}
        </ul>
      ) : null}
      {hints.length > 0 ? <p className="text-sm text-pretty text-muted-foreground">{hints.join(' ')}</p> : null}
    </section>
  )
}

// Where the service mounts the volume now, and what the deploy on its way changes of that, or else the next, as a sentence
function mountText(v: Volume, { live, coming, draft, release }: ReturnType<typeof mountsOf>) {
  const deploying = release !== undefined && coming !== live
  const next = deploying ? coming : draft
  const [from, until] = deploying ? [`once v${release} is live`, `until v${release} is live`] : ['from the next deploy on', 'until the next deploy']
  if (v.deleting) return 'Being deleted.'
  if (!live && !next) return 'Not mounted. What was in it stays until you delete it.'
  const path = (at?: string) => <span className="font-mono text-xs">{at}</span>
  if (!live) return <>Mounted at {path(next)} {from}.</>
  if (next === live) return <>Mounted at {path(live)}.</>
  return <>Mounted at {path(live)} {until}{next ? <>, then at {path(next)}</> : null}.</>
}

// One volume: where it's mounted, where its data is, and what can be done with it
function VolumeRow({
  volume: v,
  service: s,
  canChange,
  onChanged,
  onDeleted,
}: {
  volume: Volume
  service: Service
  canChange: boolean
  onChanged: (message: string) => void
  onDeleted: () => void
}) {
  const mountRef = useRef<ConfirmDialogHandle>(null)
  const unmountRef = useRef<ConfirmDialogHandle>(null)
  const growRef = useRef<ConfirmDialogHandle>(null)
  const deleteRef = useRef<ConfirmDialogHandle>(null)
  // Whether its class's disks can grow, which only the cluster says
  const { data: grows = false } = useQuery({
    ...volumeOptionsQuery(s.projectId),
    enabled: canChange && v.storageClass !== undefined,
    select: (o) => o.storageClasses.some((c) => c.name === v.storageClass && c.grows),
  })
  const mounts = mountsOf(s, v)
  const path = mounts.draft
  return (
    <li className="flex items-start gap-2 border-b px-3 py-3 text-sm last:border-b-0">
      <div className="flex min-w-0 flex-1 flex-col gap-1">
        <span className="font-medium wrap-anywhere">{v.name}</span>
        <p className="text-pretty wrap-anywhere">{mountText(v, mounts)}</p>
        <p className="text-pretty wrap-anywhere text-muted-foreground">
          {v.usedBytes === undefined ? `${holds(v)}, ${whereIs(v)}.` : `${holds(v)}, ${whereIs(v)}${v.readAt ? `, read ${ago(v.readAt)}` : ''}.`}
        </p>
        {v.problem ? <p className="text-pretty wrap-anywhere">{v.problem}</p> : null}
      </div>
      {canChange && !v.deleting ? (
        <RowMenu
          name={v.name}
          items={[
            { label: path ? 'Change folder…' : 'Mount again…', dialogRef: mountRef },
            ...(grows ? [{ label: 'Make larger…', dialogRef: growRef }] : []),
            ...(path ? [{ label: 'Take off…', dialogRef: unmountRef }] : []),
            ...(mounts.used ? [] : [{ label: 'Delete…', dialogRef: deleteRef, destructive: true }]),
          ]}
        />
      ) : null}
      <MountVolume ref={mountRef} volume={v} service={s} path={path} onDone={() => onChanged(path ? `Changed where ${v.name} is mounted.` : `Mounted ${v.name} again.`)} />
      <UnmountVolume ref={unmountRef} volume={v} service={s} onDone={() => onChanged(`Took ${v.name} off ${s.name}.`)} />
      <GrowVolume ref={growRef} volume={v} onDone={() => onChanged(`${v.name} is larger.`)} />
      <DeleteVolume ref={deleteRef} volume={v} onDone={onDeleted} />
    </li>
  )
}
