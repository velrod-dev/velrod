import { useSuspenseQuery } from '@tanstack/react-query'
import { Link, Outlet, createFileRoute, notFound } from '@tanstack/react-router'
import { getGetClusterSuspenseQueryOptions } from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'
import { LoadError } from '@/components/load-error'
import { PageBody } from '@/components/page-body'
import { PageTabs } from '@/components/page-tabs'
import { clusterStateQuery, reads, useLiveUpdates } from '@/lib/metrics'
import { NotFound } from '@/components/not-found'
import { tabClass } from '@/lib/styles'

export const Route = createFileRoute('/_signed-in/clusters/$clusterId')({
  // Before any of its pages loads, so a cluster that isn't there shows as not found at once
  beforeLoad: async ({ context: { queryClient }, params: { clusterId } }) => {
    await queryClient.query(getGetClusterSuspenseQueryOptions(clusterId)).catch((err: unknown) => {
      if (err instanceof ApiError && err.status === 404) throw notFound()
      throw err
    })
  },
  loader: async ({ context: { queryClient }, params: { clusterId } }) => {
    const [res] = await Promise.all([queryClient.query(getGetClusterSuspenseQueryOptions(clusterId)), queryClient.query(clusterStateQuery(clusterId))])
    // The page's h1, which the root layout reads
    return { title: successData(res).name }
  },
  // In place of its pages, inside the app's layout
  notFoundComponent: NotFound,
  head: ({ loaderData }) => ({ meta: [{ title: `${loaderData?.title ?? 'Cluster'} | Velrod` }] }),
  // Its page fills the panel, so the error screen brings the padding other pages get from the layout
  errorComponent: ({ error }) => (
    <PageBody>
      <LoadError title="Couldn't load the cluster." error={error} />
    </PageBody>
  ),
  component: ClusterLayout,
})

// The cluster's pages, as links: Overview once Velrod has read the cluster, and Operations, its checks, setup, upgrades
// and removal
function ClusterLayout() {
  const { clusterId } = Route.useParams()
  const { data: state } = useSuspenseQuery({ ...clusterStateQuery(clusterId), ...useLiveUpdates() })
  return (
    <>
      {reads(state) ? (
        <PageTabs label="Cluster">
          <li>
            <Link to="/clusters/$clusterId" params={{ clusterId }} activeOptions={{ exact: true, includeSearch: false }} className={tabClass}>
              Overview
            </Link>
          </li>
          <li>
            <Link to="/clusters/$clusterId/operations" params={{ clusterId }} activeOptions={{ includeSearch: false }} className={tabClass}>
              Operations
            </Link>
          </li>
        </PageTabs>
      ) : null}
      <Outlet />
    </>
  )
}
