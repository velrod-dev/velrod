import { useSuspenseQuery } from '@tanstack/react-query'
import { Link, Outlet, createFileRoute, notFound } from '@tanstack/react-router'
import { getGetNodeSuspenseQueryOptions } from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'
import { LoadError } from '@/components/load-error'
import { PageBody } from '@/components/page-body'
import { PageTabs } from '@/components/page-tabs'
import { nodeHealthQuery, reads, useLiveUpdates } from '@/lib/metrics'
import { NotFound } from '@/components/not-found'
import { tabClass } from '@/lib/styles'

export const Route = createFileRoute('/_signed-in/nodes/$nodeId')({
  // Before any of its pages loads, so a node that isn't there shows as not found at once
  beforeLoad: async ({ context: { queryClient }, params: { nodeId } }) => {
    await queryClient.query(getGetNodeSuspenseQueryOptions(nodeId)).catch((err: unknown) => {
      if (err instanceof ApiError && err.status === 404) throw notFound()
      throw err
    })
  },
  loader: async ({ context: { queryClient }, params: { nodeId } }) => {
    const [res] = await Promise.all([queryClient.query(getGetNodeSuspenseQueryOptions(nodeId)), queryClient.query(nodeHealthQuery(nodeId))])
    const node = successData(res)
    // The page's h1, which the root layout reads: the node's name, which only its cluster's makes unique
    return { title: node.name, cluster: { id: node.clusterId, name: node.clusterName } }
  },
  // In place of its pages, inside the app's layout
  notFoundComponent: NotFound,
  head: ({ loaderData }) => ({ meta: [{ title: loaderData ? `${loaderData.title} in ${loaderData.cluster.name} | Velrod` : 'Node | Velrod' }] }),
  // Each of its pages fills the panel, so the error screen brings the padding other pages get from the layout
  errorComponent: ({ error }) => (
    <PageBody>
      <LoadError title="Couldn't load the node." error={error} />
    </PageBody>
  ),
  component: NodeLayout,
})

// The node's pages, as links: Overview once Velrod has read the node, and Operations, its checks, setup and removal
function NodeLayout() {
  const { nodeId } = Route.useParams()
  const { data: health } = useSuspenseQuery({ ...nodeHealthQuery(nodeId), ...useLiveUpdates() })
  return (
    <>
      {reads(health) ? (
        <PageTabs label="Node">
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
        </PageTabs>
      ) : null}
      <Outlet />
    </>
  )
}
