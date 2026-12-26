import { useId, useRef, type ReactNode, type Ref } from 'react'
import { useDeleteService, type Service } from '@/api/api.gen'
import { ChoiceGroup } from '@/components/choice-group'
import { ConfirmDialog, type ConfirmDialogHandle } from '@/components/confirm-dialog'
import { useRefreshServices } from '@/hooks/use-refresh-services'
import { volumeNames } from '@/lib/volumes'

/**
 * Asks before deleting a service for good, from a button of its own when it's given a label, or else through ref. One with
 * data in volumes keeps it in the project, unless it's chosen to go too.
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
  const formRef = useRef<HTMLFormElement>(null)
  const id = useId()
  const held = s.volumes.filter((v) => v.made)
  const several = held.length > 1
  return (
    <ConfirmDialog
      ref={ref}
      label={label}
      title={`Delete ${s.name}?`}
      intro={`Its replicas stop at once, and the project's other services can no longer reach ${s.hostname}. Its settings, variables and releases go too. It can't be undone.`}
      confirm={`Delete ${s.name}`}
      pendingLabel="Deleting…"
      destructive
      errorTitle={`Velrod didn't delete ${s.name}.`}
      formId={held.length > 0 ? `${id}-form` : undefined}
      onOpen={() => formRef.current?.reset()}
      onConfirm={() => {
        const volumes = formRef.current && (new FormData(formRef.current).get('volumes') as 'keep' | 'delete')
        return remove.mutateAsync({ serviceId: s.id, params: volumes ? { volumes } : undefined })
      }}
      onDone={() => {
        refresh(s.id)
        onDeleted()
      }}
    >
      {held.length > 0 ? (
        <form id={`${id}-form`} ref={formRef} aria-label={`Delete ${s.name}`} onSubmit={(e) => e.preventDefault()}>
          <ChoiceGroup<'keep' | 'delete'>
            id={`${id}-volumes`}
            name="volumes"
            legend={several ? 'Its volumes' : 'Its volume'}
            hint={volumeNames(held)}
            defaultValue="keep"
            choices={[
              {
                value: 'keep',
                label: several ? 'Keep them' : 'Keep it',
                description: `Another service of the project can take ${several ? 'them' : 'it'}. The project's Settings list ${several ? 'them' : 'it'} meanwhile.`,
              },
              {
                value: 'delete',
                label: several ? 'Delete them too' : 'Delete it too',
                description: `With everything in ${several ? 'them' : 'it'}. Nothing brings that back.`,
              },
            ]}
          />
        </form>
      ) : null}
    </ConfirmDialog>
  )
}
