import type { NodeRole, NodeStatus } from '@/api/api.gen'

export const roleLabels: Record<NodeRole, string> = { 'control-plane': 'Control plane', worker: 'Worker' }

// Statuses that change on their own as a run goes on, so a page showing them asks again
export const busyStatuses: ReadonlySet<NodeStatus> = new Set(['checking', 'setting-up', 'upgrading', 'rolling-back'])

// Statuses of a node only checks have changed, which no setup has reached
export const checkedOnly: ReadonlySet<NodeStatus> = new Set(['not-checked', 'checking', 'checks-failed', 'checked'])
