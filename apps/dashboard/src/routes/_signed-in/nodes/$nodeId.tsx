import { useSuspenseQuery } from '@tanstack/react-query'
import { Link, Outlet, createFileRoute, notFound } from '@tanstack/react-router'
import { getGetNodeSuspenseQueryOptions } from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'
import { LoadError } from '@/components/load-error'
import { PageBody } from '@/components/page-body'
import { NotFound } from '@/routes/_signed-in'
import { nodeHealthQuery, readsNode } from '@/lib/metrics'

export const Route = createFileRoute('/_signed-in/nodes/$nodeId')({
  // Before any of its pages loads, so a node that isn't there shows as not found at once
  beforeLoad: async ({ context: { queryClient }, params: { nodeId } }) => {
    await queryClient.query(getGetNodeSuspenseQueryOptions(nodeId)).catch((err: unknown) => {
      if (err instanceof ApiError && err.status === 404) throw notFound()
      throw err
    })
  },
  loader: async ({ context: { queryClient }, params: { nodeId } }) => {
    const res = await queryClient.query(getGetNodeSuspenseQueryOptions(nodeId))
    await queryClient.query(nodeHealthQuery(nodeId))
    // The page's h1, which the root layout reads
    return { title: successData(res).name }
  },
  // In place of its pages, inside the app's layout
  notFoundComponent: NotFound,
  head: ({ loaderData }) => ({ meta: [{ title: `${loaderData?.title ?? 'Node'} | Velrod` }] }),
  // Each of its pages fills the panel, so the error screen brings the padding other pages get from the layout
  errorComponent: ({ error }) => (
    <PageBody>
      <LoadError title="Couldn't load the node." error={error} />
    </PageBody>
  ),
  component: NodeLayout,
})

const tabClass =
  'relative flex h-10 items-center px-3 text-sm text-muted-foreground outline-hidden hover:text-foreground focus-visible:ring-3 focus-visible:ring-ring focus-visible:ring-inset aria-[current=page]:text-foreground aria-[current=page]:after:absolute aria-[current=page]:after:inset-x-3 aria-[current=page]:after:bottom-0 aria-[current=page]:after:border-b-2 aria-[current=page]:after:border-foreground'

// The node's pages, as links: Overview once Velrod has read the node, and Operations, its checks, setup and removal
function NodeLayout() {
  const { nodeId } = Route.useParams()
  const { data: health } = useSuspenseQuery(nodeHealthQuery(nodeId))
  return (
    <>
      {readsNode(health) ? (
        <nav aria-label="Node" className="sticky top-0 z-10 shrink-0 border-b bg-background px-1">
          <ul className="flex">
            <li>
              <Link to="/nodes/$nodeId" params={{ nodeId }} activeOptions={{ exact: true, includeSearch: false }} className={tabClass}>
                Overview
              </Link>
            </li>
            <li>
              <Link to="/nodes/$nodeId/operations" params={{ nodeId }} activeOptions={{ includeSearch: false }} className={tabClass}>
                Operations
              </Link>
            </li>
          </ul>
        </nav>
      ) : null}
      <Outlet />
    </>
  )
}
