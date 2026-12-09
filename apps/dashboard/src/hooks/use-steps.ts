import { useLayoutEffect, useRef, useState, type FormEvent } from 'react'
import { flushSync } from 'react-dom'
import { useSearchWriter } from '@/hooks/use-search-writer'
import { changedValues, restoreValues, searchValue, type FormSearch } from '@/lib/form-search'

export type StepInfo = { id: string; title: string }

// Every step's values, by control name
function formValues(forms: (HTMLFormElement | null)[]) {
  const all = new Map<string, string>()
  for (const form of forms) {
    if (form) for (const [key, value] of new FormData(form)) all.set(key, String(value))
  }
  return all
}

/**
 * A form in steps, each its own <form> so Next validates only its fields; snapshot holds all values as a step opens.
 * The open step and what the person entered stay in the page's search params, given as search, so a reload or going
 * back opens the form as they left it. The open step is under "step", so no control may have that name.
 */
export function useSteps(steps: readonly StepInfo[], search: FormSearch) {
  const forms = useRef<(HTMLFormElement | null)[]>([])
  const headings = useRef<(HTMLHeadingElement | null)[]>([])
  const [current, setCurrent] = useState(0)
  // The furthest step reached, so the progress list can go back to any step up to it
  const [reached, setReached] = useState(0)
  const [snapshot, setSnapshot] = useState<Map<string, string>>()
  // The search params the page opened with, which the form is restored from once
  const [opened] = useState(search)
  const write = useSearchWriter()

  const values = () => formValues(forms.current)

  // For changes made in script, like a field filled in for the person; their own edits save themselves
  const save = () =>
    write(() => {
      const next: FormSearch = {}
      const open = forms.current.findIndex((form) => form && !form.hidden)
      if (open > 0) next.step = steps[open].id
      for (const form of forms.current) {
        if (form) for (const [name, value] of changedValues(form)) next[name] = searchValue(value)
      }
      return next
    })

  // Before the first paint, so the form never shows its empty first step
  useLayoutEffect(() => {
    if (Object.keys(opened).length === 0) return
    for (const form of forms.current) if (form) restoreValues(form, opened)
    // Each step up to the first incomplete one can be gone back to, and the saved step opens unless it's past that
    const incomplete = forms.current.findIndex((form) => form && !form.checkValidity())
    const last = incomplete === -1 ? steps.length - 1 : incomplete
    setCurrent(Math.min(Math.max(steps.findIndex((s) => s.id === opened.step), 0), last))
    setReached(last)
    setSnapshot(formValues(forms.current))
  }, [opened, steps])

  // Its heading takes focus, unless the step opens to show an error, which focuses the field instead
  const show = (index: number, focusHeading = true) => {
    flushSync(() => {
      setCurrent(index)
      setReached((r) => Math.max(r, index))
      setSnapshot(values())
    })
    if (focusHeading) headings.current[index]?.focus()
    save()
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
    onChange: save,
    onBack: index > 0 ? () => show(index - 1) : undefined,
    next: steps[index + 1]?.title,
  })

  return {
    snapshot,
    values,
    // Takes the snapshot again, as once fields drawn after a step opened get their values
    refresh: () => setSnapshot(values()),
    save,
    show,
    openFirstInvalid,
    step,
    // The form of a step, or the step a control is in, like a field the server rejected
    form: (index: number) => forms.current[index] ?? null,
    stepOf: (control: Element) => forms.current.findIndex((form) => form?.contains(control)),
    stepperProps: { steps, current, reached, onSelect: goTo },
  }
}
