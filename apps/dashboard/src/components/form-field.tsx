import { CircleAlertIcon } from 'lucide-react'
import type { ComponentProps, ReactNode } from 'react'
import { Field, FieldDescription, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { cn } from '@/lib/utils'

/**
 * A field's inline error. Hidden until the className reveals it, usually from the field's :user-invalid state; it
 * stays in the page so that state can show it, and useFieldValidity links it to the field while shown.
 */
export function FieldErrorText({ id, className, children }: { id: string; className: string; children: ReactNode }) {
  return (
    <p id={id} className={cn('hidden items-start gap-1.5 text-sm text-destructive', className)}>
      <CircleAlertIcon role="img" aria-label="Error" className="mt-0.5 size-4 shrink-0" />
      <span>{children}</span>
    </p>
  )
}

type TextFieldProps = {
  id: string
  name: string
  label: string
  hint?: ReactNode
  // Shown when the browser's own constraints fail
  constraintMessage: string
  // Set when the server rejected the submitted value
  serverError?: string
  onEdit?: (name: string) => void
  optional?: boolean
} & Omit<ComponentProps<typeof Input>, 'id' | 'name' | 'required'>

// A labelled text input with its hint and inline error; required unless optional
export function TextField({
  id,
  name,
  label,
  hint,
  constraintMessage,
  serverError,
  onEdit,
  optional = false,
  ...inputProps
}: TextFieldProps) {
  const message = serverError ?? constraintMessage
  return (
    <Field>
      <FieldLabel htmlFor={id}>
        {label}
        {optional ? <span className="font-normal text-muted-foreground">(optional)</span> : null}
      </FieldLabel>
      {/* Hints sit above the input so autofill popups and on-screen keyboards don't cover them */}
      {hint ? <FieldDescription id={`${id}-hint`}>{hint}</FieldDescription> : null}
      <Input
        {...inputProps}
        id={id}
        name={name}
        required={!optional}
        aria-describedby={hint ? `${id}-hint` : undefined}
        data-error={`${id}-error`}
        className="peer h-9 pointer-coarse:h-12"
        onInput={() => onEdit?.(name)}
        onInvalid={(e) => {
          // Give the browser's own bubble the same clear message as the inline error
          if (!e.currentTarget.validity.customError) e.currentTarget.setCustomValidity(message)
        }}
      />
      <FieldErrorText id={`${id}-error`} className="peer-user-invalid:flex">
        {message}
      </FieldErrorText>
    </Field>
  )
}

// Errors from a rejected submit that belong to no single field, or a request that failed outright
export function FormErrors({ title, errors }: { title: string; errors: string[] }) {
  if (errors.length === 0) return null
  return (
    <div role="alert" className="flex items-start gap-2 rounded-lg border border-destructive/40 p-3 text-sm">
      <CircleAlertIcon role="img" aria-label="Error" className="mt-0.5 size-4 shrink-0 text-destructive" />
      <div className="flex flex-col gap-1">
        <p className="font-medium">{title}</p>
        {errors.map((error) => (
          <p key={error} className="text-muted-foreground">
            {error}
          </p>
        ))}
      </div>
    </div>
  )
}
