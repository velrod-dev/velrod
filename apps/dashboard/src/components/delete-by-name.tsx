import { useId, useState, type ComponentProps, type ReactNode } from 'react'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { TextField } from '@/components/form-field'
import { useApiForm } from '@/hooks/use-api-form'
import { identifierInput } from '@/lib/forms'

/**
 * A ConfirmDialog that deletes what's called name, once that's typed, as for data nothing brings back. Where no data goes, as
 * with a project that has no volumes, asksName is false and it only confirms. Children are fields that decide what goes.
 */
export function DeleteByName<T>({
  name,
  asksName = true,
  onOpen,
  onConfirm,
  children,
  ...dialog
}: { name: string; asksName?: boolean; children?: ReactNode; onConfirm: () => Promise<T> } & Omit<
  ComponentProps<typeof ConfirmDialog<T>>,
  'children' | 'destructive' | 'formId' | 'onConfirm'
>) {
  const form = useApiForm({ name: 'The name' })
  const id = useId()
  const [typed, setTyped] = useState('')
  const wrong = `Type "${name}", as it's written.`
  const asks = asksName || !!children
  return (
    <ConfirmDialog
      {...dialog}
      destructive
      formId={asks ? `${id}-form` : undefined}
      onOpen={() => {
        form.reset()
        setTyped('')
        onOpen?.()
      }}
      onConfirm={asks ? () => form.submit(onConfirm) : onConfirm}
    >
      {asks ? (
        <form id={`${id}-form`} ref={form.formRef} aria-label={`Delete ${name}`} onSubmit={(e) => e.preventDefault()} className="flex flex-col gap-5">
          {children}
          {asksName ? (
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
          ) : null}
          <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
        </form>
      ) : null}
    </ConfirmDialog>
  )
}
