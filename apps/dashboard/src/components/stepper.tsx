import { Link, type LinkProps } from '@tanstack/react-router'
import { CheckIcon } from 'lucide-react'
import type { FormEvent, ReactNode } from 'react'
import { Button, buttonVariants } from '@/components/ui/button'
import { FieldGroup } from '@/components/ui/field'
import type { StepInfo } from '@/hooks/use-steps'
import { cn } from '@/lib/utils'

// The progress list of a form in steps. With onSelect, steps up to the furthest one reached are buttons; the rest can't
// be skipped to. The lines between steps fill the list's width, and are --step-line long when it's only as wide as its
// steps.
export function Stepper({
  steps,
  current,
  reached,
  onSelect,
  className,
}: {
  steps: readonly StepInfo[]
  current: number
  reached: number
  onSelect?: (index: number) => void
  className?: string
}) {
  return (
    <nav aria-label="Progress" className={className}>
      <ol className="flex items-center gap-3">
        {steps.map((step, i) => {
          const isCurrent = i === current
          const done = i < reached && !isCurrent
          const marker = (
            <>
              <span
                className={cn(
                  'flex size-6 shrink-0 items-center justify-center rounded-full border text-xs tabular-nums',
                  isCurrent
                    ? 'border-foreground bg-foreground text-background'
                    : done
                      ? 'border-foreground/40'
                      : 'text-muted-foreground',
                )}
              >
                {done ? <CheckIcon aria-hidden="true" className="size-3.5" /> : i + 1}
              </span>
              {/* On phones only the current step's name shows; the others stay readable */}
              <span
                className={cn(
                  'text-sm whitespace-nowrap',
                  isCurrent ? 'font-medium' : 'text-muted-foreground max-sm:sr-only',
                )}
              >
                {step.title}
                {done ? <span className="sr-only"> (completed)</span> : null}
              </span>
            </>
          )
          return (
            <li
              key={step.id}
              aria-current={isCurrent ? 'step' : undefined}
              className="flex min-w-0 items-center gap-3 not-last:flex-1"
            >
              {onSelect && i <= reached && !isCurrent ? (
                <button
                  type="button"
                  onClick={() => onSelect(i)}
                  className="flex items-center gap-2 rounded-md outline-none focus-visible:outline-hidden focus-visible:ring-3 focus-visible:ring-ring hover:[&>span:last-child]:text-foreground"
                >
                  {marker}
                </button>
              ) : (
                <span className="flex items-center gap-2">{marker}</span>
              )}
              {i < steps.length - 1 ? <span aria-hidden="true" className="h-px min-w-[var(--step-line,--spacing(3))] flex-1 bg-border" /> : null}
            </li>
          )
        })}
      </ol>
    </nav>
  )
}

// One step, hidden while inactive: out of the tab order and accessibility tree, but keeping what was typed
export function Step({
  id,
  title,
  hidden,
  formRef,
  headingRef,
  onSubmit,
  onChange,
  onBack,
  next,
  cancelTo,
  submit,
  children,
}: {
  id: string
  title: string
  hidden: boolean
  formRef: (el: HTMLFormElement | null) => void
  headingRef: (el: HTMLHeadingElement | null) => void
  onSubmit: (e: FormEvent<HTMLFormElement>) => void
  // Any control in the step changed
  onChange: () => void
  onBack?: () => void
  next?: string
  // Where Cancel on the first step leads
  cancelTo: LinkProps['to']
  // The last step's submit button, in place of Next, or null for a step with no way on, like a cluster Velrod can't connect
  submit?: ReactNode
  children: ReactNode
}) {
  return (
    <form
      ref={formRef}
      method="post"
      hidden={hidden}
      aria-labelledby={`step-${id}-heading`}
      onSubmit={onSubmit}
      onChange={onChange}
      className="flex flex-col gap-5"
    >
      {/* Shown in the progress list; here for screen readers, to name the form and take focus as the step opens */}
      <h2 ref={headingRef} id={`step-${id}-heading`} tabIndex={-1} className="sr-only">
        {title}
      </h2>
      <FieldGroup className="gap-5">
        {children}
        <div className="flex flex-wrap items-center justify-between gap-2 border-t pt-5">
          {onBack ? (
            <Button type="button" variant="outline" onClick={onBack}>
              Back
            </Button>
          ) : (
            <Link to={cancelTo} className={buttonVariants({ variant: 'outline' })}>
              Cancel
            </Link>
          )}
          {submit === undefined ? <Button type="submit">Next: {next}</Button> : submit}
        </div>
      </FieldGroup>
    </form>
  )
}
