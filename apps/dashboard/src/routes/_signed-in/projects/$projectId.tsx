import { useQueryClient } from '@tanstack/react-query'
import { Link, Outlet, createFileRoute, notFound } from '@tanstack/react-router'
import { useEffect } from 'react'
import { getListProjectsQueryKey, useVisitProject } from '@/api/api.gen'
import { ApiError } from '@/api/fetch'
import { LoadError } from '@/components/load-error'
import { NotFound } from '@/components/not-found'
import { Deploy } from '@/components/operate'
import { PageBody } from '@/components/page-body'
import { PageTabs } from '@/components/page-tabs'
import { projectQuery } from '@/lib/projects'
import { tabClass } from '@/lib/styles'

export const Route = createFileRoute('/_signed-in/projects/$projectId')({
  // Before any of its pages loads, so a project that isn't there shows as not found at once
  beforeLoad: async ({ context: { queryClient }, params: { projectId } }) => {
    await queryClient.query(projectQuery(projectId)).catch((err: unknown) => {
      if (err instanceof ApiError && err.status === 404) throw notFound()
      throw err
    })
  },
  // The page's h1, which the root layout reads
  loader: async ({ context: { queryClient }, params: { projectId } }) => ({
    title: (await queryClient.query(projectQuery(projectId))).name,
  }),
  // In place of its pages, inside the app's layout
  notFoundComponent: NotFound,
  head: ({ loaderData }) => ({ meta: [{ title: `${loaderData?.title ?? 'Project'} | Velrod` }] }),
  // Its pages fill the panel, so the error screen brings the padding other pages get from the layout
  errorComponent: ({ error }) => (
    <PageBody>
      <LoadError title="Couldn't load the project." error={error} />
    </PageBody>
  ),
  component: ProjectLayout,
})

// The project's pages, as links, once it's recorded that you opened it, which Recent projects go by
function ProjectLayout() {
  const { projectId } = Route.useParams()
  const queryClient = useQueryClient()
  const { mutate: visit } = useVisitProject()
  useEffect(() => {
    visit({ projectId }, { onSuccess: () => void queryClient.invalidateQueries({ queryKey: getListProjectsQueryKey() }) })
  }, [projectId, visit, queryClient])
  return (
    <>
      <PageTabs label="Project">
        <li>
          <Link to="/projects/$projectId" params={{ projectId }} activeOptions={{ exact: true, includeSearch: false }} className={tabClass}>
            Overview
          </Link>
        </li>
        <Deploy>
          <li>
            <Link to="/projects/$projectId/settings" params={{ projectId }} activeOptions={{ includeSearch: false }} className={tabClass}>
              Settings
            </Link>
          </li>
        </Deploy>
      </PageTabs>
      <Outlet />
    </>
  )
}
