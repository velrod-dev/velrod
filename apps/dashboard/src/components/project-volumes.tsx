import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { useRef, useState } from 'react'
import type { Project, Service, Volume } from '@/api/api.gen'
import type { ConfirmDialogHandle } from '@/components/confirm-dialog'
import { Notice } from '@/components/notice'
import { RowMenu } from '@/components/row-menu'
import { DeleteVolume } from '@/components/volume-dialogs'
import { useAllowed } from '@/hooks/use-allowed'
import { useLiveUpdates } from '@/lib/metrics'
import { ago } from '@/lib/format'
import { servicesQuery } from '@/lib/services'
import { textLink } from '@/lib/styles'
import { holds, mountsOf, volumeSection, volumesQuery, whereIs } from '@/lib/volumes'

/** The project's volumes: which service each is of, or that it was kept from one that's gone, which here is where it's deleted. */
export function ProjectVolumes({ project }: { project: Project }) {
  const queryClient = useQueryClient()
  const canDeploy = useAllowed('deploy') && !project.deleting
  const volumes = useQuery({
    ...volumesQuery(),
    // Sooner while one goes
    ...useLiveUpdates((list: Volume[]) => list.some((v) => v.projectId === project.id && v.deleting)),
    select: (list) => list.filter((v) => v.projectId === project.id),
  })
  const { data: services = [] } = useQuery(servicesQuery(project.id))
  const [notice, setNotice] = useState('')
  const headingRef = useRef<HTMLHeadingElement>(null)
  return (
    <section aria-labelledby="project-volumes-heading" className="flex flex-col gap-3">
      <h3 id="project-volumes-heading" ref={headingRef} tabIndex={-1} className="text-sm font-medium outline-none">
        Volumes
      </h3>
      <Notice message={notice} />
      {volumes.isError ? (
        <p className="text-sm text-muted-foreground">Velrod couldn't load them. It tries again in a few seconds.</p>
      ) : !volumes.data ? (
        <p className="text-sm text-muted-foreground">Loading them…</p>
      ) : volumes.data.length === 0 ? (
        <p className="text-sm text-pretty text-muted-foreground">
          None. A volume keeps what a service writes across its releases.{canDeploy ? " Add one on the service's Volumes tab." : ''}
        </p>
      ) : (
        <ul className="flex flex-col rounded-lg border">
          {volumes.data.map((v) => (
            <VolumeRow
              key={v.id}
              volume={v}
              service={services.find((s) => s.id === v.serviceId)}
              canDelete={canDeploy}
              onDeleted={() => {
                setNotice(`Deleting ${v.name}.`)
                void queryClient.invalidateQueries({ queryKey: volumesQuery().queryKey })
                headingRef.current?.focus()
              }}
            />
          ))}
        </ul>
      )}
    </section>
  )
}

function VolumeRow({ volume: v, service: s, canDelete, onDeleted }: { volume: Volume; service?: Service; canDelete: boolean; onDeleted: () => void }) {
  const deleteRef = useRef<ConfirmDialogHandle>(null)
  const used = s && mountsOf(s, v).used
  return (
    <li className="flex items-start gap-2 border-b px-3 py-3 text-sm last:border-b-0">
      <div className="flex min-w-0 flex-1 flex-col gap-1">
        <span className="font-medium wrap-anywhere">{v.name}</span>
        <p className="text-pretty wrap-anywhere">
          {v.deleting ? (
            'Being deleted.'
          ) : s ? (
            <>
              {used ? 'Used by' : 'Not used now, but still of'}{' '}
              <Link
                to="/projects/$projectId"
                params={{ projectId: v.projectId }}
                search={{ service: s.id, tab: 'volumes' }}
                hash={volumeSection(v)}
                className={textLink(true)}
              >
                {s.name}
              </Link>
              .
            </>
          ) : (
            `Kept from a service that was deleted.${canDelete ? ' Another can take it, as you add a volume to it.' : ''}`
          )}
        </p>
        <p className="text-pretty wrap-anywhere text-muted-foreground">
          {holds(v)}, {whereIs(v)}
          {v.readAt ? `, read ${ago(v.readAt)}` : ''}.
        </p>
        {v.problem ? <p className="text-pretty wrap-anywhere">{v.problem}</p> : null}
      </div>
      {canDelete && !v.deleting && !used ? <RowMenu name={v.name} items={[{ label: 'Delete…', dialogRef: deleteRef, destructive: true }]} /> : null}
      <DeleteVolume ref={deleteRef} volume={v} onDone={onDeleted} />
    </li>
  )
}
