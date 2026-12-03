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
