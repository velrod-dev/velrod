import { CircleCheckIcon, CircleDashedIcon, CircleXIcon, LoaderCircleIcon } from 'lucide-react'
import type { ReactNode } from 'react'
import type { NodeStatus } from '@/api/api.gen'

const labels: Record<NodeStatus, string> = {
  'not-checked': 'Not checked',
  checking: 'Checking',
  'checks-failed': 'Checks failed',
  checked: 'Checked',
  'setting-up': 'Setting up',
  'set-up': 'Set up',
  'setup-failed': 'Setup failed',
  'rolling-back': 'Rolling back',
  'rollback-failed': 'Rollback failed',
}

const iconClass = 'size-4 shrink-0'
const busy = <LoaderCircleIcon aria-hidden="true" className={`${iconClass} text-muted-foreground motion-safe:animate-spin`} />
const failed = <CircleXIcon aria-hidden="true" className={`${iconClass} text-destructive`} />

// Only a set-up node gets the success color: a checked one has setup still to come
const icons: Record<NodeStatus, ReactNode> = {
  'not-checked': <CircleDashedIcon aria-hidden="true" className={`${iconClass} text-muted-foreground`} />,
  checking: busy,
  'checks-failed': failed,
  checked: <CircleCheckIcon aria-hidden="true" className={`${iconClass} text-muted-foreground`} />,
  'setting-up': busy,
  'set-up': <CircleCheckIcon aria-hidden="true" className={`${iconClass} text-success`} />,
  'setup-failed': failed,
  'rolling-back': busy,
  'rollback-failed': failed,
}

// Statuses that change on their own as a run goes on, so a page showing them asks again
export const busyStatuses: ReadonlySet<NodeStatus> = new Set(['checking', 'setting-up', 'rolling-back'])

// Where a node is, as an icon and the word for it; the word carries the meaning, so the icon is hidden
export function NodeStatusLabel({ status }: { status: NodeStatus }) {
  return (
    <span className="inline-flex items-center gap-1.5">
      {icons[status]}
      {labels[status]}
    </span>
  )
}
