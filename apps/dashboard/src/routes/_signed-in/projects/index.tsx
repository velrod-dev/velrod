import { useSuspenseQuery } from '@tanstack/react-query'
import { Link, createFileRoute } from '@tanstack/react-router'
import { BoxesIcon, PlusIcon } from 'lucide-react'
import { useEffect, useState } from 'react'
import { getListClustersSuspenseQueryOptions, type Project, type Service } from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { LoadError } from '@/components/load-error'
import { Notice } from '@/components/notice'
import { Deploy } from '@/components/operate'
import { NewProjectCard, ProjectCard } from '@/components/project-card'
import { buttonVariants } from '@/components/ui/button'
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from '@/components/ui/empty'
import { useAllowed } from '@/hooks/use-allowed'
import { useFollowed, type Leaving, type LeavingSays } from '@/hooks/use-followed'
import { useLiveUpdates } from '@/lib/metrics'
import { projectsQuery } from '@/lib/projects'
import { allServicesQuery, serviceBusy, servicesByProject } from '@/lib/services'

// Every project, as a card each, with where it runs
export const Route = createFileRoute('/_signed-in/projects/')({
  staticData: { title: 'Projects', live: true },
  head: () => ({ meta: [{ title: 'Projects | Velrod' }] }),
  // Set when a project's settings start deleting it, to follow it here until it's gone
  validateSearch: (search: Record<string, unknown>): { deleting?: string } => ({
    deleting: typeof search.deleting === 'string' ? search.deleting : undefined,
  }),
  loader: ({ context: { queryClient } }) =>
    Promise.all([
      queryClient.query(projectsQuery()),
      queryClient.query(allServicesQuery()),
      queryClient.query({ ...getListClustersSuspenseQueryOptions(), staleTime: 'static' }),
    ]),
  errorComponent: ({ error }) => <LoadError title="Couldn't load the projects." error={error} />,
  component: ProjectsPage,
})

const deleting = (p: Project): Leaving => ({ id: p.id, name: p.name, leaving: p.deleting })
const deletionSays: LeavingSays = {
  gone: (name) => `Deleted ${name}.`,
  // A project being deleted stays so until its namespace has gone
  stayed: (name) => `${name} isn't being deleted any more.`,
}

function ProjectsPage() {
  const { deleting: deletingName } = Route.useSearch()
  // Sooner while Velrod deletes a project
  const { data: projects } = useSuspenseQuery({ ...projectsQuery(), ...useLiveUpdates((list: Project[]) => list.some((p) => p.deleting)) })
  const { data: services } = useSuspenseQuery({ ...allServicesQuery(), ...useLiveUpdates((list: Service[]) => list.some(serviceBusy)) })
  const byProject = servicesByProject(services)
  const [notice, setNotice] = useState(
    deletingName ? `Deleting ${deletingName}: Velrod deletes its namespace on its cluster, with everything in it, first.` : '',
  )
  // The notice leaves the URL once shown, so reloading the page doesn't say it again
  const navigate = Route.useNavigate()
  useEffect(() => {
    if (deletingName) void navigate({ search: {}, replace: true })
  }, [deletingName, navigate])
  useFollowed(projects, deleting, deletionSays, setNotice)

  return (
    <div className="flex flex-col gap-4">
      <Notice message={notice} />
      {projects.length === 0 ? (
        <EmptyProjects />
      ) : (
        // Cards share four rows each, which their subgrids line up across a row
        <ul className="grid grid-cols-[repeat(auto-fill,minmax(min(100%,20rem),1fr))] gap-4">
          {projects.map((p) => (
            <li key={p.id} className="row-span-4 grid grid-rows-subgrid">
              <ProjectCard project={p} services={byProject.get(p.id) ?? []} heading="h2" />
            </li>
          ))}
          <Deploy>
            <li className="row-span-4 grid grid-rows-subgrid">
              <NewProjectCard />
            </li>
          </Deploy>
        </ul>
      )}
    </div>
  )
}

// No projects yet: how to make one, which needs a cluster that's set up first
function EmptyProjects() {
  const deploy = useAllowed('deploy')
  const { data: clusters } = useSuspenseQuery({
    ...getListClustersSuspenseQueryOptions(),
    staleTime: 'static',
    select: (res) => successData(res).items,
  })
  const ready = clusters.some((c) => c.setUp && !c.deleting)
  return (
    <Empty className="border border-dashed">
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <BoxesIcon aria-hidden="true" />
        </EmptyMedia>
        <EmptyTitle>
          <h2>No projects yet</h2>
        </EmptyTitle>
        <EmptyDescription>
          A project holds services that belong together, like an app and its database, in a namespace of its own on a
          cluster.{' '}
          {!ready
            ? "Projects run on a cluster that's set up, and none is yet."
            : deploy
              ? 'Make one to deploy into.'
              : 'An operator or admin can make one.'}
        </EmptyDescription>
      </EmptyHeader>
      {deploy ? (
        <EmptyContent>
          {ready ? (
            <Link to="/projects/new" className={buttonVariants()}>
              <PlusIcon aria-hidden="true" />
              New project
            </Link>
          ) : (
            <Link to="/clusters" className={buttonVariants({ variant: 'outline' })}>
              Go to Clusters
            </Link>
          )}
        </EmptyContent>
      ) : null}
    </Empty>
  )
}
