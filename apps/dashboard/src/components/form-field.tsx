import { CheckIcon, CircleAlertIcon, CircleCheckIcon, EyeIcon, EyeOffIcon } from 'lucide-react'
import { useLayoutEffect, useRef, useState, type ComponentProps, type ReactNode, type RefObject } from 'react'
import { Button } from '@/components/ui/button'
import { Field, FieldDescription, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { focusRing } from '@/lib/styles'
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

/**
 * A rule the field's value has to meet, below it: a muted check that turns green, beside text that darkens, once the
 * value meets it. A screen reader hears it with the field, and hears it again, said to be met, once it is.
 */
export function FieldRule({ id, met, children }: { id: string; met: boolean; children: ReactNode }) {
  return (
    <p
      id={id}
      aria-live="polite"
      aria-atomic="true"
      className={cn('flex items-center gap-1.5 text-sm', met ? 'text-foreground' : 'text-muted-foreground')}
    >
      {met ? (
        <CircleCheckIcon aria-hidden="true" className="size-4 shrink-0 text-success" />
      ) : (
        <CheckIcon aria-hidden="true" className="size-4 shrink-0" />
      )}
      <span>{children}</span>
      {met ? <span className="sr-only">, met</span> : null}
    </p>
  )
}

type TextFieldProps = {
  id: string
  name: string
  label: string
  hint?: ReactNode
  // A rule the value has to meet, shown below the input, as a FieldRule with the id `${id}-rule`
  rule?: { text: string; met: boolean }
  // Shown when the browser's own constraints fail
  constraintMessage: string
  // What's wrong with the value by a rule of the field's own, which holds the form back while there is something
  problem?: string
  // Set when the server rejected the submitted value
  serverError?: string
  onEdit?: (name: string) => void
  optional?: boolean
  // Another way to set the value, before the input on its line, such as a slider
  beside?: ReactNode
  // What acts on the value, after the input on its line, such as a button that saves it
  action?: ReactNode
  // For one of a list's fields, whose columns say what they are: its label is only for a screen reader
  hideLabel?: boolean
} & Omit<ComponentProps<typeof Input>, 'id' | 'name' | 'required' | 'ref'>

// A labelled text input with its hint and inline error; required unless optional. A password one can be shown, so
// people can check what they typed.
export function TextField({
  id,
  name,
  label,
  hint,
  rule,
  constraintMessage,
  problem = '',
  serverError,
  onEdit,
  optional = false,
  beside,
  action,
  hideLabel = false,
  ...inputProps
}: TextFieldProps) {
  const message = serverError ?? (problem || constraintMessage)
  const inputRef = useRef<HTMLInputElement>(null)
  // An error goes when what it was about does, even where another field is what changed, or gave this one its value
  useLayoutEffect(() => {
    inputRef.current?.setCustomValidity(serverError ?? problem)
  }, [serverError, problem, optional, inputProps.value])
  const [revealed, setRevealed] = useState(false)
  const password = inputProps.type === 'password'
  return (
    <Field>
      <FieldLabel htmlFor={id} className={cn(hideLabel && 'sr-only')}>
        {label}
        {optional && !hideLabel ? <span className="font-normal text-muted-foreground">(optional)</span> : null}
      </FieldLabel>
      {/* Hints sit above the input so autofill popups and on-screen keyboards don't cover them */}
      {hint ? <FieldDescription id={`${id}-hint`}>{hint}</FieldDescription> : null}
      {/* The input sits in a wrapper with a password's toggle, so the wrapper is the peer that reveals the error */}
      <div className={cn('peer relative', beside && 'flex items-center gap-4', action && 'flex items-center gap-2')}>
        {beside}
        <Input
          {...inputProps}
          ref={inputRef}
          type={password && revealed ? 'text' : inputProps.type}
          id={id}
          name={name}
          required={!optional}
          aria-describedby={[hint && `${id}-hint`, rule && `${id}-rule`].filter(Boolean).join(' ') || undefined}
          data-error={`${id}-error`}
          data-rule={problem}
          className={cn('h-9 pointer-coarse:h-12', password && 'pe-10 pointer-coarse:pe-13', inputProps.className)}
          onInput={(e) => {
            inputProps.onInput?.(e)
            onEdit?.(name)
          }}
          onInvalid={(e) => {
            // Give the browser's own bubble the same clear message as the inline error
            if (!e.currentTarget.validity.customError) e.currentTarget.setCustomValidity(message)
          }}
        />
        {password ? (
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            aria-pressed={revealed}
            onClick={() => setRevealed((shown) => !shown)}
            className="absolute inset-y-0 inset-e-1 my-auto text-muted-foreground pointer-coarse:size-10"
          >
            {revealed ? <EyeOffIcon aria-hidden="true" /> : <EyeIcon aria-hidden="true" />}
            <span className="sr-only">Show {label.toLowerCase()}</span>
          </Button>
        ) : null}
        {action}
      </div>
      {rule ? (
        <FieldRule id={`${id}-rule`} met={rule.met}>
          {rule.text}
        </FieldRule>
      ) : null}
      <FieldErrorText id={`${id}-error`} className="peer-has-[input:user-invalid]:flex">
        {message}
      </FieldErrorText>
    </Field>
  )
}

// A labelled field of several lines, or of one that can run long, which grows with what it holds. Its message, while it
// has one, holds the form back, and shows once the field's been left.
export function TextAreaField({
  id,
  label,
  hint,
  message = '',
  optional = false,
  hideLabel = false,
  className,
  ref: given,
  ...textareaProps
}: {
  id: string
  label: string
  hint?: ReactNode
  hideLabel?: boolean
  message?: string
  optional?: boolean
  ref?: RefObject<HTMLTextAreaElement | null>
} & Omit<ComponentProps<'textarea'>, 'id' | 'ref'>) {
  const own = useRef<HTMLTextAreaElement>(null)
  const ref = given ?? own
  // Before anything can submit the value it's about; useFieldValidity keeps it through edits that leave it the same
  useLayoutEffect(() => {
    ref.current?.setCustomValidity(message)
  }, [ref, message])
  return (
    <Field>
      <FieldLabel htmlFor={id} className={cn(hideLabel && 'sr-only')}>
        {label}
        {optional ? <span className="font-normal text-muted-foreground">(optional)</span> : null}
      </FieldLabel>
      {hint ? <FieldDescription id={`${id}-hint`}>{hint}</FieldDescription> : null}
      <textarea
        {...textareaProps}
        ref={ref}
        id={id}
        aria-describedby={hint ? `${id}-hint` : undefined}
        data-error={`${id}-error`}
        data-rule={message}
        // As the text inputs are
        className={cn(
          'peer field-sizing-content w-full min-w-0 rounded-lg border border-input bg-transparent px-2.5 py-1.5 font-mono text-base transition-colors outline-none placeholder:text-muted-foreground focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring aria-invalid:border-destructive aria-invalid:ring-3 aria-invalid:ring-destructive/20 aria-invalid:focus-visible:ring-destructive md:text-sm dark:bg-input/30 dark:aria-invalid:border-destructive/50 dark:aria-invalid:ring-destructive/40',
          className,
        )}
      />
      <FieldErrorText id={`${id}-error`} className="peer-user-invalid:flex">
        {message}
      </FieldErrorText>
    </Field>
  )
}

// A native checkbox drawn by hand, so it follows the theme everywhere; forced colors get the system one back
export function Checkbox({ className, ...props }: Omit<ComponentProps<'input'>, 'type'>) {
  return (
    <span className="relative flex size-4 shrink-0">
      <input
        type="checkbox"
        {...props}
        className={cn(
          focusRing,
          'peer size-4 appearance-none rounded-[4px] border border-input bg-background checked:border-primary checked:bg-primary focus-visible:border-ring disabled:opacity-50 dark:bg-input/30 dark:checked:bg-primary forced-colors:appearance-auto',
          className,
        )}
      />
      <CheckIcon
        aria-hidden="true"
        strokeWidth={3}
        className="pointer-events-none absolute inset-0 m-auto hidden size-3 text-primary-foreground peer-checked:block forced-colors:hidden"
      />
    </span>
  )
}

// A checkbox and its label as one target, tall enough for a finger on touch screens. Left without checked, it keeps its
// own.
export function CheckboxField({
  id,
  name,
  label,
  hint,
  checked,
  onChange,
}: {
  id: string
  name: string
  label: string
  hint?: string
  checked?: boolean
  onChange?: (checked: boolean) => void
}) {
  return (
    <div className="flex flex-col gap-1">
      <Label htmlFor={id} className="min-h-6 cursor-pointer gap-3 pointer-coarse:min-h-11">
        <Checkbox
          id={id}
          name={name}
          checked={checked}
          onChange={onChange ? (e) => onChange(e.currentTarget.checked) : undefined}
          aria-describedby={hint ? `${id}-hint` : undefined}
        />
        {label}
      </Label>
      {hint ? (
        <p id={`${id}-hint`} className="ps-7 text-sm text-muted-foreground">
          {hint}
        </p>
      ) : null}
    </div>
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

/** The account's email, shown read-only, so password managers save a password set beside it under it. */
export function UsernameField({ id, email, hint }: { id: string; email: string; hint?: ReactNode }) {
  return (
    <TextField
      id={id}
      name="email"
      label="Email"
      hint={hint}
      type="email"
      autoComplete="username"
      readOnly
      defaultValue={email}
      className="bg-muted/50 dark:bg-muted/50"
      // A read-only field is never checked
      constraintMessage=""
    />
  )
}
