import { useEffect, useRef, type RefObject } from 'react'

type Field = HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement

const isField = (target: EventTarget | null): target is Field =>
  target instanceof HTMLInputElement ||
  target instanceof HTMLSelectElement ||
  target instanceof HTMLTextAreaElement

// Text as a screen reader reads it: icons' text alternatives in, aria-hidden text out
function spokenText(node: Node): string {
  const copy = node.cloneNode(true) as Element
  copy.querySelectorAll('[aria-hidden="true"]').forEach((n) => n.remove())
  copy
    .querySelectorAll('[role="img"][aria-label]')
    .forEach((n) => n.replaceWith(`${n.getAttribute('aria-label')}: `))
  return (copy.textContent ?? '').replace(/\s+/g, ' ').trim()
}

// Lists a field's error message (the id in data-error) in aria-describedby only while it shows,
// because text that aria-describedby references is announced even when it's hidden
function linkError(el: Field, shown: boolean) {
  const errorId = el.dataset.error
  if (!errorId) return
  const ids = (el.getAttribute('aria-describedby') ?? '').split(/\s+/).filter((id) => id && id !== errorId)
  if (shown) ids.push(errorId)
  if (ids.length) el.setAttribute('aria-describedby', ids.join(' '))
  else el.removeAttribute('aria-describedby')
}

/**
 * Keeps each field's aria-invalid and error message link in step with :user-invalid, so a
 * screen reader reports an error only once it is shown, and announces errors that appear when
 * the user leaves a field through the polite live region. Fields name their error element's id
 * in data-error, and give in data-rule what's wrong with their value by a rule of their own, which they also set with
 * setCustomValidity. Editing a field clears any other error set with that, such as a server-side one.
 * The root is a form, or an element holding several, like the steps of a multi-step form.
 */
export function useFieldValidity(
  rootRef: RefObject<HTMLElement | null>,
  announcerRef: RefObject<HTMLElement | null>,
) {
  const syncAll = useRef<() => void>(null)
  useEffect(() => {
    const root = rootRef.current
    const announcer = announcerRef.current
    if (!root || !announcer) return
    const fields = () => root.querySelectorAll<Field>('input, select, textarea')

    let timer: ReturnType<typeof setTimeout> | undefined
    let announcedField: Field | undefined
    const flagged = new WeakSet<Field>()
    const announced = new WeakSet<Field>()

    const announce = (el: Field) => {
      const error = el.dataset.error ? document.getElementById(el.dataset.error) : null
      if (!error) return
      const label = el.labels?.[0] ? `${spokenText(el.labels[0])}: ` : ''
      clearTimeout(timer)
      announcer.textContent = ''
      announcedField = el
      // Wait until the screen reader has announced the field that receives focus next
      timer = setTimeout(() => {
        announcer.textContent = label + spokenText(error)
      }, 500)
    }

    const sync = (el: Field, shouldAnnounce = false) => {
      if (el.matches(':user-invalid')) {
        if (shouldAnnounce && !announced.has(el)) {
          announce(el)
          announced.add(el)
        }
        el.setAttribute('aria-invalid', 'true')
        linkError(el, true)
        flagged.add(el)
      } else if (flagged.has(el) || el.getAttribute('aria-invalid') !== 'true') {
        el.setAttribute('aria-invalid', 'false')
        linkError(el, false)
        flagged.delete(el)
        announced.delete(el)
        if (announcedField === el) {
          clearTimeout(timer)
          announcer.textContent = ''
        }
      }
    }

    // Firefox and Safari report an empty required field as invalid from the start otherwise
    syncAll.current = () => {
      for (const el of fields()) sync(el)
    }
    syncAll.current()

    // A radio is valid or not with its whole group, so a change to one updates them all
    const group = (el: Field): Field[] =>
      el instanceof HTMLInputElement && el.type === 'radio' && el.form && el.name
        ? [...el.form.querySelectorAll<HTMLInputElement>(`input[type=radio][name="${CSS.escape(el.name)}"]`)]
        : [el]

    const onBlur = (e: Event) => isField(e.target) && sync(e.target, true)
    const onChange = (e: Event) => {
      if (!isField(e.target)) return
      for (const el of group(e.target)) sync(el, el === e.target)
    }
    const onInput = (e: Event) => {
      if (!isField(e.target)) return
      // A server-side message no longer applies once the value changes, but a rule of the field's own does until the field
      // renders another, so each is synced after that
      const edited = group(e.target)
      for (const el of edited) el.setCustomValidity(el.dataset.rule ?? '')
      setTimeout(() => {
        for (const el of edited) sync(el)
      })
    }
    // A failed submit focuses the first invalid field, which reads its error, so don't announce
    const onInvalid = (e: Event) => {
      if (!isField(e.target)) return
      // Open a closed disclosure around it, or the browser can't focus it or show its error
      const details = e.target.closest('details')
      if (details) details.open = true
      announced.add(e.target)
      sync(e.target)
    }
    // Reset clears :user-invalid only after the event, so sync each field afterwards. What was wrong with the values before
    // no longer is
    const onReset = () => {
      setTimeout(() => {
        for (const el of fields()) el.setCustomValidity(el.dataset.rule ?? '')
        syncAll.current?.()
      })
    }

    root.addEventListener('blur', onBlur, true)
    root.addEventListener('change', onChange, true)
    root.addEventListener('input', onInput)
    root.addEventListener('invalid', onInvalid, true)
    root.addEventListener('reset', onReset, true)
    return () => {
      clearTimeout(timer)
      root.removeEventListener('blur', onBlur, true)
      root.removeEventListener('change', onChange, true)
      root.removeEventListener('input', onInput)
      root.removeEventListener('invalid', onInvalid, true)
      root.removeEventListener('reset', onReset, true)
    }
  }, [rootRef, announcerRef])

  // Rendering can change what a field needs without an event of its own, as when another makes it optional
  useEffect(() => syncAll.current?.())
}
