import { Link } from '@tanstack/react-router'
import { Fragment } from 'react'
import { cn } from '@/lib/utils'

type Named = { id: string; name: string }

/**
 * A node's name, linking to its page. Among other text it's underlined; heading a table's row, where its place says
 * it's a link, only on hover.
 */
export function NodeLink({ node, inline = false }: { node: Named; inline?: boolean }) {
  return (
    <Link
      to="/nodes/$nodeId"
      params={{ nodeId: node.id }}
      className={cn(
        'rounded-sm underline-offset-4 outline-none focus-visible:outline-hidden focus-visible:ring-3 focus-visible:ring-ring',
        inline ? 'underline' : 'hover:underline',
      )}
    >
      {node.name}
    </Link>
  )
}

const listFormat = new Intl.ListFormat('en-GB', { type: 'conjunction' })

// Nodes as a list in a sentence, "worker-1, worker-2 and worker-3", each name linking to its page
export function NodeLinks({ nodes }: { nodes: Named[] }) {
  const parts = listFormat.formatToParts(nodes.map((n) => n.name))
  return (
    <>
      {parts.map((part, i) =>
        part.type === 'element' ? (
          // The names come in order, so the parts before say which node this is
          <NodeLink key={i} node={nodes[parts.slice(0, i).filter((p) => p.type === 'element').length]} inline />
        ) : (
          <Fragment key={i}>{part.value}</Fragment>
        ),
      )}
    </>
  )
}
