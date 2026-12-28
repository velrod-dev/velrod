import { useState } from 'react'
import { flushSync } from 'react-dom'
import { ApiError } from '@/api/fetch'
import { plural } from '@/lib/clusters'

// "Address" + "is already used" reads as a sentence; a message that ends in its own punctuation keeps it
const sentence = (label: string, message: string) => `${label} ${message}${/[.?!]$/.test(message) ? '' : '.'}`

// What's wrong with one field, as few can be read at once
const inBrief = (messages: string[]) =>
  [...messages.slice(0, 3), ...(messages.length > 3 ? [`${plural(messages.length - 3, 'more has', 'more have')} something to fix.`] : [])].join(' ')

type TextControl = HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement
const isTextControl = (el: unknown): el is TextControl =>
  (el instanceof HTMLInputElement && el.type !== 'radio' && el.type !== 'checkbox') ||
  el instanceof HTMLSelectElement ||
  el instanceof HTMLTextAreaElement

/**
 * The field errors of a rejected submit, shown on the fields they name like any other invalid input. Fields are
 * found by name, so form controls are named after the API's field paths (like nodes[0].address), and labels gives
 * the name each message continues ("Address" + " is already used").
 */
export function useServerErrors(labels: Record<string, string>) {
  const [errors, setErrors] = useState<Record<string, string>>({})

  // Editing a field drops its error, which no longer applies
  const clear = (name: string) =>
    setErrors((current) => {
      if (!(name in current)) return current
      const next = { ...current }
      delete next[name]
      return next
    })

  /**
   * Marks the fields err names and moves focus to the first, after reveal has made it visible (by switching to its
   * step, say). Returns what couldn't go on a field, to show elsewhere.
   */
  const show = (root: HTMLElement, err: Error, reveal?: (control: HTMLElement) => void): string[] => {
    const fieldErrors = (err instanceof ApiError ? err.problem?.errors : undefined) ?? []
    if (fieldErrors.length === 0) return [err.message]

    const named = (name: string) => root.querySelector(`[name="${CSS.escape(name)}"]`)
    const placed = new Map<TextControl, string[]>()
    const unplaced: string[] = []
    for (const { field, message } of fieldErrors) {
      // One in what a field holds, as variables.PORT is in the variables, goes on that field, by its own name
      const [, whole, part] = /^([^.]+)\.(.+)$/.exec(field) ?? []
      const [label, control] = field in labels || !part ? [labels[field], named(field)] : [part, named(whole)]
      if (label && isTextControl(control)) {
        placed.set(control, [...(placed.get(control) ?? []), sentence(label, message)])
      } else {
        unplaced.push(sentence(labels[field] ?? field, message))
      }
    }
    if (placed.size === 0) return unplaced
    const said = new Map([...placed].map(([control, all]) => [control, inBrief(all)]))
    const messages = Object.fromEntries([...said].map(([control, message]) => [control.name, message]))

    // Render the messages first, so they are in place when focus reaches the field
    flushSync(() => setErrors(messages))
    for (const [control, message] of said) {
      control.setCustomValidity(message)
      // A field in a closed disclosure can't take focus or show its error
      const details = control.closest('details')
      if (details) details.open = true
    }
    const [first] = [...placed.keys()].sort((a, b) =>
      a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING ? -1 : 1,
    )
    reveal?.(first)
    // A blocked submit marks the form's fields as interacted with, so their inline errors show, and focuses the first
    first.form?.requestSubmit()
    // Below a field taller than the window, its message would be out of sight
    document.getElementById(first.dataset.error ?? '')?.scrollIntoView({ block: 'nearest' })
    return unplaced
  }

  // Drops every message, like when removing a list item shifts the fields the errors were named after
  const reset = () => setErrors({})

  return { errors, clear, reset, show }
}
