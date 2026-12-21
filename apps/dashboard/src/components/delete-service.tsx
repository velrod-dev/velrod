import type { ReactNode, Ref } from 'react'
import { useDeleteService, type Service } from '@/api/api.gen'
import { ConfirmDialog, type ConfirmDialogHandle } from '@/components/confirm-dialog'
import { useRefreshServices } from '@/hooks/use-refresh-services'

/** Asks before deleting a service for good, from a button of its own when it's given a label, or else through ref. */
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
      onConfirm={() => remove.mutateAsync({ serviceId: s.id })}
      onDone={() => {
        refresh(s.id)
        onDeleted()
      }}
    />
  )
}
