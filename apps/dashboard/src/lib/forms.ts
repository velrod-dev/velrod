// Identifiers, not prose: no autocorrect, capitalization or spellcheck
export const identifierInput = {
  autoComplete: 'off',
  autoCapitalize: 'none',
  autoCorrect: 'off',
  spellCheck: false,
} as const

export const nodeLabels = {
  name: 'Node name',
  address: 'Address',
  sshPort: 'SSH port',
  sshUser: 'SSH user',
  internalIp: 'Internal IP',
}

// The labels the API's messages about a node continue, keyed by field path, for useServerErrors
export const nodeFieldLabels = (namePrefix = '') =>
  Object.fromEntries(Object.entries(nodeLabels).map(([key, label]) => [namePrefix + key, label]))

/**
 * A form's values if it's filled in. If it isn't, it's marked as a submit attempt marks it, with the first field that
 * needs something focused, and there are none: for a dialog whose form says what to start.
 */
export function validForm(form: HTMLFormElement | null): FormData | undefined {
  if (!form) return undefined
  if (form.checkValidity()) return new FormData(form)
  form.requestSubmit()
  return undefined
}
