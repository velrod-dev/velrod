import { useQueryClient } from '@tanstack/react-query'
import { Link, Outlet, createFileRoute, notFound, useMatches } from '@tanstack/react-router'
import { ActivityIcon, ScrollTextIcon, SettingsIcon, WorkflowIcon, type LucideIcon } from 'lucide-react'
import { useEffect } from 'react'
import { getListProjectsQueryKey, useVisitProject } from '@/api/api.gen'
import { ApiError } from '@/api/fetch'
import { LoadError } from '@/components/load-error'
import { NotFound } from '@/components/not-found'
import { PageBody } from '@/components/page-body'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import { projectQuery } from '@/lib/projects'
import { focusRing } from '@/lib/styles'
import { cn } from '@/lib/utils'

export const Route = createFileRoute('/_signed-in/projects/$projectId')({
  // The project takes the window: its rail of pages, beside the one that shows
  staticData: { workspace: true },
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

// The project's pages, a collapsed rail of icons each named in a tooltip, once it's recorded that you opened it, which
// Recent projects go by. A page that doesn't fill the space scrolls in it, padded.
function ProjectLayout() {
  const { projectId } = Route.useParams()
  const queryClient = useQueryClient()
  const { mutate: visit } = useVisitProject()
  const fill = useMatches({ select: (matches) => !!matches.at(-1)?.staticData.fill })
  useEffect(() => {
    visit({ projectId }, { onSuccess: () => void queryClient.invalidateQueries({ queryKey: getListProjectsQueryKey() }) })
  }, [projectId, visit, queryClient])
  return (
    <>
      <nav aria-label="Project" className="flex shrink-0 flex-col items-center gap-1 border-e px-1.5 py-2">
        <ul className="flex flex-col gap-1">
          <RailLink to="/projects/$projectId" projectId={projectId} icon={WorkflowIcon} label="Canvas" exact />
          <RailLink to="/projects/$projectId/observability" projectId={projectId} icon={ActivityIcon} label="Observability" />
          <RailLink to="/projects/$projectId/logs" projectId={projectId} icon={ScrollTextIcon} label="Logs" />
          <RailLink to="/projects/$projectId/settings" projectId={projectId} icon={SettingsIcon} label="Settings" />
        </ul>
      </nav>
      <div className={cn('flex min-w-0 flex-1 flex-col', fill ? 'min-h-0' : 'overflow-y-auto')}>
        {fill ? (
          <Outlet />
        ) : (
          <PageBody>
            <Outlet />
          </PageBody>
        )}
      </div>
    </>
  )
}

// One of the project's pages, as its icon, named by its tooltip to the eye and its hidden text to a screen reader
function RailLink({
  to,
  projectId,
  icon: Icon,
  label,
  exact = false,
}: {
  to: '/projects/$projectId' | '/projects/$projectId/observability' | '/projects/$projectId/logs' | '/projects/$projectId/settings'
  projectId: string
  icon: LucideIcon
  label: string
  exact?: boolean
}) {
  return (
    <li>
      <Tooltip>
        <TooltipTrigger
          render={
            <Link
              to={to}
              params={{ projectId }}
              activeOptions={{ exact, includeSearch: false }}
              className={cn(
                focusRing,
                'grid size-9 place-items-center rounded-md text-muted-foreground hover:bg-muted hover:text-foreground aria-[current=page]:bg-muted aria-[current=page]:text-foreground',
                'forced-colors:aria-[current=page]:outline-2 forced-colors:aria-[current=page]:outline-solid',
              )}
            />
          }
        >
          <Icon aria-hidden="true" className="size-4.5" />
          <span className="sr-only">{label}</span>
        </TooltipTrigger>
        <TooltipContent side="right">{label}</TooltipContent>
      </Tooltip>
    </li>
  )
}
