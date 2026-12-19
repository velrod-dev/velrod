import type { Node } from '@/api/api.gen'
import { StateBadge } from '@/components/state-badge'
import { lifecycleState } from '@/lib/states'

// Where Velrod is with a node, as an icon and the word for it. A node rolled back to be removed says so.
export function NodeStatusLabel({ node }: { node: Pick<Node, 'status' | 'removing'> }) {
  return <StateBadge state={lifecycleState(node)} />
}
