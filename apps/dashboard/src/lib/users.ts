import type { Role } from '@/api/api.gen'
import type { Choice } from '@/components/choice-group'

// From the least a role lets someone do to the most, each one adding to the last
export const roleChoices: Choice<Role>[] = [
  { value: 'viewer', label: 'Viewer', description: 'Sees every cluster and node, with their logs, and changes nothing.' },
  {
    value: 'operator',
    label: 'Operator',
    description: 'Also creates, connects, changes and removes clusters and nodes, and runs their checks, setups and upgrades.',
  },
  { value: 'admin', label: 'Admin', description: 'Also invites people, and changes their roles.' },
]

// A role as it reads inside a sentence, as in "invited you as an operator"
export const roleInSentence: Record<Role, string> = { admin: 'an admin', operator: 'an operator', viewer: 'a viewer' }

// A link that works once, to a page that reads its token after the #, which browsers never send to the server
export const oneTimeLink = (path: '/join' | '/reset', token: string) => `${window.location.origin}${path}#${token}`
