import { Outlet, createFileRoute, notFound } from '@tanstack/react-router'
import { getGetClusterSuspenseQueryOptions } from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'
import { LoadError } from '@/components/load-error'
import { PageBody } from '@/components/page-body'
import { NotFound } from '@/routes/_signed-in'

export const Route = createFileRoute('/_signed-in/clusters/$clusterId')({
  // Before any of its pages loads, so a cluster that isn't there shows as not found at once
  beforeLoad: async ({ context: { queryClient }, params: { clusterId } }) => {
    await queryClient.query(getGetClusterSuspenseQueryOptions(clusterId)).catch((err: unknown) => {
      if (err instanceof ApiError && err.status === 404) throw notFound()
      throw err
    })
  },
  loader: async ({ context: { queryClient }, params: { clusterId } }) => {
    const res = await queryClient.query(getGetClusterSuspenseQueryOptions(clusterId))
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
  component: Outlet,
})
