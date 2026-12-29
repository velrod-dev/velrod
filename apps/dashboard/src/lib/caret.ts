// Where the caret was as each field was last left, which opening a dialog does
const left = new WeakMap<HTMLTextAreaElement, [number, number]>()

export const rememberCaret = (el: HTMLTextAreaElement) => left.set(el, [el.selectionStart, el.selectionEnd])

// Puts text where the caret was, or at the end, and typing goes on after it. It's as if typed, so the form sees it too
export function insertAtCaret(el: HTMLTextAreaElement, text: string) {
  const [start, end] = left.get(el) ?? [el.value.length, el.value.length]
  el.focus()
  el.setRangeText(text, start, end, 'end')
  rememberCaret(el)
  el.dispatchEvent(new Event('input', { bubbles: true }))
}
