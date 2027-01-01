import { useQuery } from '@tanstack/react-query'
import { useId, useState, type ReactNode, type Ref } from 'react'
import { useDeleteService, type Service } from '@/api/api.gen'
import { ChoiceGroup } from '@/components/choice-group'
import type { ConfirmDialogHandle } from '@/components/confirm-dialog'
import { DeleteByName } from '@/components/delete-by-name'
import { useRefreshServices } from '@/hooks/use-refresh-services'
import { nameList } from '@/lib/format'
import { servicesQuery, usersOf } from '@/lib/services'
import { volumeNames } from '@/lib/volumes'

// What becomes of its volumes
type Volumes = 'keep' | 'delete'

/**
 * Asks before deleting a service for good, from a button of its own when it's given a label, or else through ref. One with
 * data in volumes keeps it in the project, unless it's chosen to go too, which asks for the service's name.
 */
export function DeleteServiceDialog({
  ref,
  service: s,
  label,
  onDeleted,
}: {
  ref?: Ref<ConfirmDialogHandle>
  service: Service
  label?: ReactNode
  onDeleted: () => void
}) {
  const refresh = useRefreshServices(s.projectId)
  const remove = useDeleteService()
  const id = useId()
  const [volumes, setVolumes] = useState<Volumes>('keep')
  const held = s.volumes.filter((v) => v.made)
  const several = held.length > 1
  // Its data then opens only with a password that goes with the service, and a new database makes its own
  const needsPassword = (s.database?.fixedVariables ?? []).length > 0
  const { data: services = [] } = useQuery(servicesQuery(s.projectId))
  const users = usersOf(s, services).map((o) => o.name)
  const used = users.length > 0 ? ` ${nameList(users)} can't deploy until ${users.length === 1 ? 'its' : 'their'} variables no longer refer to it.` : ''
  return (
    <DeleteByName
      ref={ref}
      label={label}
      name={s.name}
      asksName={held.length > 0 && volumes === 'delete'}
      title={`Delete ${s.name}?`}
      intro={`Its replicas stop at once, and the project's other services can no longer reach ${s.hostname}. Its settings, variables and releases go too.${used} It can't be undone.`}
      confirm={`Delete ${s.name}`}
      pendingLabel="Deleting…"
      errorTitle={`Velrod didn't delete ${s.name}.`}
      onOpen={() => setVolumes('keep')}
      onConfirm={() => remove.mutateAsync({ serviceId: s.id, params: { volumes } })}
      onDone={() => {
        refresh(s.id)
        onDeleted()
      }}
    >
      {held.length > 0 ? (
        <ChoiceGroup<Volumes>
          id={`${id}-volumes`}
          name="volumes"
          legend={several ? 'Its volumes' : 'Its volume'}
          hint={volumeNames(held)}
          defaultValue="keep"
          onChoose={setVolumes}
          choices={[
            {
              value: 'keep',
              label: several ? 'Keep them' : 'Keep it',
              description: needsPassword
                ? "Copy its password first: it's deleted with the service, and the data can't be read without it. A new database can't take the volume."
                : s.bucket
                  ? "Its files stay, in a form only their bucket could read. A new bucket can't take the volume."
                  : `Another service of the project can take ${several ? 'them' : 'it'}. The project's Settings list ${several ? 'them' : 'it'} meanwhile.`,
            },
            {
              value: 'delete',
              label: several ? 'Delete them too' : 'Delete it too',
              description: `With everything in ${several ? 'them' : 'it'}. Nothing brings that back.`,
            },
          ]}
        />
      ) : null}
    </DeleteByName>
  )
}
