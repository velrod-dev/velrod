import { BaseEdge, Handle, Position, type EdgeProps } from '@xyflow/react'
import type { ServiceLink } from '@/lib/canvas'
import { cn } from '@/lib/utils'

/** The line from a service's card to one it uses. */
export function UsesLine({ markerEnd, data }: EdgeProps<ServiceLink>) {
  if (!data) return null
  return (
    <BaseEdge
      path={data.path}
      markerEnd={markerEnd}
      interactionWidth={0}
      style={{ stroke: 'var(--muted-foreground)', strokeWidth: data.open ? 2.5 : 1.5 }}
      className={cn(!data.open && 'opacity-80')}
    />
  )
}

/** What React Flow ties a card's lines to, which it draws none without. They find their own ends, so it's never seen. */
export const LinkAnchors = () => (
  <>
    <Handle type="source" position={Position.Right} isConnectable={false} className="invisible" />
    <Handle type="target" position={Position.Left} isConnectable={false} className="invisible" />
  </>
)
