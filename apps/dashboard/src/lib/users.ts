import type { Role } from '@/api/api.gen'
import type { Choice } from '@/components/choice-group'

// An account's role by name; a node's is lib/nodes' roleLabels
export const accountRoleLabels: Record<Role, string> = { admin: 'Admin', operator: 'Operator', viewer: 'Viewer' }

// What each role lets someone do, as choosing one says it
const roleDescriptions: Record<Role, string> = {
  viewer: 'Sees every cluster, node and project, with their logs, and changes nothing.',
  operator:
    'Also creates, connects, changes and removes clusters and nodes, runs their checks, setups and upgrades, makes projects, and deploys services, whose variables they can read.',
  admin: 'Also invites people, and changes their roles.',
}

// From the least a role lets someone do to the most, each one adding to the last
export const roleChoices: Choice<Role>[] = (['viewer', 'operator', 'admin'] as const).map((role) => ({
  value: role,
  label: accountRoleLabels[role],
  description: roleDescriptions[role],
}))

// A role as it reads inside a sentence, as in "invited you as an operator"
export const roleInSentence: Record<Role, string> = { admin: 'an admin', operator: 'an operator', viewer: 'a viewer' }

// A link that works once, to a page that reads its token after the #, which browsers never send to the server
export const oneTimeLink = (path: '/join' | '/reset', token: string) => `${window.location.origin}${path}#${token}`
