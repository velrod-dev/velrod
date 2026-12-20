import type { ReactNode } from 'react'
import { useAllowed } from '@/hooks/use-allowed'

/**
 * What changes clusters and nodes, rendered only for a role that may: operators and admins. Each action wraps itself in
 * it, so no page decides who sees its buttons, and a row whose actions all go shows none.
 */
export function Operate({ children }: { children: ReactNode }) {
  return useAllowed('operate') ? children : null
}

/** What changes projects and what runs in them, rendered only for a role that may: operators and admins. */
export function Deploy({ children }: { children: ReactNode }) {
  return useAllowed('deploy') ? children : null
}
