import { useRef, useState, type FormEvent } from 'react'
import { flushSync } from 'react-dom'

export type StepInfo = { id: string; title: string }

// A form in steps, each its own <form> so Next validates only its fields; snapshot holds all values as a step opens
export function useSteps(steps: readonly StepInfo[]) {
  const forms = useRef<(HTMLFormElement | null)[]>([])
  const headings = useRef<(HTMLHeadingElement | null)[]>([])
  const [current, setCurrent] = useState(0)
  // The furthest step reached, so the progress list can go back to any step up to it
  const [reached, setReached] = useState(0)
  const [snapshot, setSnapshot] = useState<Map<string, string>>()

  // Every step's values, by control name
  const values = () => {
    const all = new Map<string, string>()
    for (const form of forms.current) {
      if (form) for (const [key, value] of new FormData(form)) all.set(key, String(value))
    }
    return all
  }

  // Its heading takes focus, unless the step opens to show an error, which focuses the field instead
  const show = (index: number, focusHeading = true) => {
    flushSync(() => {
      setCurrent(index)
      setReached((r) => Math.max(r, index))
      setSnapshot(values())
    })
    if (focusHeading) headings.current[index]?.focus()
  }

  // Opens the first step before target that isn't valid, with its errors; false when there is none
  const openFirstInvalid = (target: number) => {
    const invalid = forms.current.slice(0, target).findIndex((form) => form && !form.checkValidity())
    if (invalid === -1) return false
    show(invalid, false)
    // A blocked submit shows every error in the step and focuses the first
    forms.current[invalid]?.requestSubmit()
    return true
  }

  // Back is always open; moving forward needs every step before the target to be valid
  const goTo = (target: number) => {
    if (target > current && openFirstInvalid(target)) return
    show(target)
  }

  // Props for each <Step>, whose form moves on when submitted; the last step's onSubmit replaces that
  const step = (index: number) => ({
    ...steps[index],
    hidden: index !== current,
    formRef: (el: HTMLFormElement | null) => {
      forms.current[index] = el
    },
    headingRef: (el: HTMLHeadingElement | null) => {
      headings.current[index] = el
    },
    onSubmit: (e: FormEvent<HTMLFormElement>) => {
      e.preventDefault()
      goTo(index + 1)
    },
    onBack: index > 0 ? () => show(index - 1) : undefined,
    next: steps[index + 1]?.title,
  })

  return {
    snapshot,
    values,
    show,
    openFirstInvalid,
    step,
    // The form of a step, or the step a control is in, like a field the server rejected
    form: (index: number) => forms.current[index] ?? null,
    stepOf: (control: Element) => forms.current.findIndex((form) => form?.contains(control)),
    stepperProps: { steps, current, reached, onSelect: goTo },
  }
}
