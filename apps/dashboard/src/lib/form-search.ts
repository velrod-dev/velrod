// A value in the URL as the router reads it, where text like 22 or true comes back as a number or boolean
export type SearchValue = string | number | boolean

export const isSearchValue = (value: unknown): value is SearchValue =>
  typeof value === 'string' || typeof value === 'number' || typeof value === 'boolean'

// A form page's search params: its controls' values by name
export type FormSearch = Record<string, SearchValue>

type Control = HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement

const isControl = (el: Element): el is Control =>
  (el instanceof HTMLInputElement || el instanceof HTMLSelectElement || el instanceof HTMLTextAreaElement) &&
  el.name !== ''

// Kept as the router reads them, since it writes what this returns: as text, 22 would go in as "22"
export function formSearch(search: Record<string, unknown>): FormSearch {
  const values: FormSearch = {}
  for (const [key, value] of Object.entries(search)) if (isSearchValue(value)) values[key] = value
  return values
}

// Text that reads as a number or boolean goes in as one, so the URL says sshPort=22 rather than sshPort="22"
export function searchValue(value: string): SearchValue {
  if (value === 'true' || value === 'false') return value === 'true'
  return value !== '' && String(Number(value)) === value ? Number(value) : value
}

const defaultOption = (select: HTMLSelectElement) =>
  ([...select.options].find((option) => option.defaultSelected) ?? select.options[0])?.value ?? ''

// The controls that differ from how the page drew them, which is all the URL needs to bring a form back
export function changedValues(form: HTMLFormElement): [string, string][] {
  const changed: [string, string][] = []
  for (const el of form.elements) {
    if (!isControl(el)) continue
    if (el instanceof HTMLInputElement && el.type === 'radio') {
      if (el.checked && !el.defaultChecked) changed.push([el.name, el.value])
    } else if (el instanceof HTMLInputElement && el.type === 'checkbox') {
      if (el.checked !== el.defaultChecked) changed.push([el.name, el.checked ? el.value : ''])
    } else if (el instanceof HTMLSelectElement) {
      if (el.value !== defaultOption(el)) changed.push([el.name, el.value])
    } else if (el.value !== el.defaultValue) {
      changed.push([el.name, el.value])
    }
  }
  return changed
}

// Puts saved values back; one that no choice has any more, like an old Kubernetes version, leaves the default
export function restoreValues(form: HTMLFormElement, saved: FormSearch) {
  for (const el of form.elements) {
    if (!isControl(el) || !Object.hasOwn(saved, el.name)) continue
    const value = String(saved[el.name])
    if (el instanceof HTMLInputElement && el.type === 'radio') {
      if (el.value === value) el.checked = true
    } else if (el instanceof HTMLInputElement && el.type === 'checkbox') {
      el.checked = el.value === value
    } else if (el instanceof HTMLSelectElement) {
      if ([...el.options].some((option) => option.value === value)) el.value = value
    } else {
      el.value = value
    }
  }
}
