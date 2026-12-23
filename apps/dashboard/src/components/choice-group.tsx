import type { ReactNode } from 'react'
import { FieldErrorText } from '@/components/form-field'
import { cn } from '@/lib/utils'

export type Choice<T extends string> = { value: T; label: string; description?: ReactNode }

// A native radio drawn by hand, so it follows the theme everywhere; forced colors get the system one back
const radioClass =
  'mt-0.5 size-4 shrink-0 appearance-none rounded-full border border-input bg-background outline-none focus-visible:outline-hidden checked:border-primary checked:bg-[radial-gradient(circle,var(--primary)_0_3.5px,transparent_4px)] dark:bg-input/30 forced-colors:appearance-auto'

// The card an option to choose is on, which all of it selects. Selection stays neutral, so a chosen card never looks like
// the red of an error
export const choiceCard =
  'flex cursor-pointer items-start gap-3 rounded-lg border p-3 transition-colors hover:bg-muted/50 has-checked:border-foreground/40 has-checked:bg-muted/60 has-focus-visible:border-ring has-focus-visible:ring-3 has-focus-visible:ring-ring has-[:user-invalid]:border-destructive pointer-coarse:p-4'

/**
 * Two to five exclusive options as radio cards, so every choice and what it means is visible at once. Each radio is
 * named by its label alone, with its description linked, and the whole card selects it.
 */
export function ChoiceGroup<T extends string>({
  id,
  name,
  legend,
  hint,
  choices,
  defaultValue,
  required = false,
  constraintMessage,
  onChoose,
  className,
}: {
  id: string
  name: string
  legend: string
  hint?: ReactNode
  choices: Choice<T>[]
  defaultValue?: T
  required?: boolean
  // Shown when nothing is chosen in a required group
  constraintMessage?: string
  // For what else depends on the choice
  onChoose?: (value: T) => void
  // For the grid of cards, e.g. its columns
  className?: string
}) {
  return (
    <fieldset
      aria-describedby={hint ? `${id}-hint` : undefined}
      className="group/choices flex flex-col gap-2"
    >
      <legend className="mb-2 text-sm leading-snug font-medium">{legend}</legend>
      {hint ? (
        <p id={`${id}-hint`} className="-mt-1 text-sm text-muted-foreground">
          {hint}
        </p>
      ) : null}
      <div className={cn('grid gap-2', className)}>
        {choices.map((choice) => {
          const choiceId = `${id}-${choice.value}`
          return (
            <label key={choice.value} className={choiceCard}>
              <input
                type="radio"
                name={name}
                value={choice.value}
                defaultChecked={choice.value === defaultValue}
                required={required}
                onChange={onChoose && (() => onChoose(choice.value))}
                aria-labelledby={`${choiceId}-label`}
                aria-describedby={choice.description ? `${choiceId}-description` : undefined}
                data-error={required ? `${id}-error` : undefined}
                onInvalid={(e) => {
                  // Give the browser's own bubble the same clear message as the inline error
                  if (constraintMessage && !e.currentTarget.validity.customError) {
                    e.currentTarget.setCustomValidity(constraintMessage)
                  }
                }}
                className={radioClass}
              />
              <span className="flex min-w-0 flex-col gap-1">
                <span id={`${choiceId}-label`} className="text-sm leading-4 font-medium">
                  {choice.label}
                </span>
                {choice.description ? (
                  <span id={`${choiceId}-description`} className="text-sm text-muted-foreground">
                    {choice.description}
                  </span>
                ) : null}
              </span>
            </label>
          )
        })}
      </div>
      {required && constraintMessage ? (
        <FieldErrorText id={`${id}-error`} className="group-has-[:user-invalid]/choices:flex">
          {constraintMessage}
        </FieldErrorText>
      ) : null}
    </fieldset>
  )
}
