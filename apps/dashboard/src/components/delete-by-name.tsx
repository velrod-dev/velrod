import { useId, useState, type ComponentProps } from 'react'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { TextField } from '@/components/form-field'
import { useApiForm } from '@/hooks/use-api-form'
import { identifierInput } from '@/lib/forms'

/**
 * A ConfirmDialog that deletes what's called name, once that's typed, as for data nothing brings back. Where less is lost,
 * as in a project with no volumes, asksName is false and it only confirms.
 */
export function DeleteByName<T>({
  name,
  asksName = true,
  onConfirm,
  ...dialog
}: { name: string; asksName?: boolean; onConfirm: () => Promise<T> } & Omit<
  ComponentProps<typeof ConfirmDialog<T>>,
  'children' | 'destructive' | 'formId' | 'onOpen' | 'onConfirm'
>) {
  const form = useApiForm({ name: 'The name' })
  const id = useId()
  const [typed, setTyped] = useState('')
  const wrong = `Type "${name}", as it's written.`
  return (
    <ConfirmDialog
      {...dialog}
      destructive
      formId={asksName ? `${id}-form` : undefined}
      onOpen={() => {
        form.reset()
        setTyped('')
      }}
      onConfirm={asksName ? () => form.submit(onConfirm) : onConfirm}
    >
      {asksName ? (
        <form id={`${id}-form`} ref={form.formRef} aria-label={`Delete ${name}`} onSubmit={(e) => e.preventDefault()}>
          <TextField
            id={`${id}-name`}
            name="name"
            label={`Type "${name}" to delete it`}
            {...identifierInput}
            constraintMessage={wrong}
            problem={typed.trim() === name || typed === '' ? undefined : wrong}
            value={typed}
            onChange={(e) => setTyped(e.currentTarget.value)}
          />
          <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
        </form>
      ) : null}
    </ConfirmDialog>
  )
}
