import { queryOptions } from '@tanstack/react-query'
import { getGetProjectQueryKey, getListProjectsQueryKey, getProject, listProjects, type Project } from '@/api/api.gen'
import { successData } from '@/api/fetch'
import type { State } from '@/lib/states'

// Every project, by name, which the Projects page and the Overview's Recent projects share
export const projectsQuery = () =>
  queryOptions({
    queryKey: getListProjectsQueryKey(),
    queryFn: async ({ signal }) => successData(await listProjects({ signal })).items,
  })

export const projectQuery = (projectId: string) =>
  queryOptions({
    queryKey: getGetProjectQueryKey(projectId),
    queryFn: async ({ signal }) => successData(await getProject(projectId, { signal })),
  })

// How many projects Recent projects shows at most
export const recentCount = 12

// The projects you opened, latest first, then those you haven't, newest first: what Recent projects shows
export function recentProjects(projects: Project[]) {
  const time = (at?: string) => (at ? Date.parse(at) : 0)
  return projects
    .toSorted((a, b) => time(b.visitedAt) - time(a.visitedAt) || time(b.createdAt) - time(a.createdAt))
    .slice(0, recentCount)
}

const suffix = '-production'

// The namespace a project runs its production environment in unless it's given another, as the server makes it: the
// name in lowercase ASCII letters and digits, without accents, each run of anything else a hyphen, and -production
export function namespaceFor(name: string) {
  const label =
    name
      .normalize('NFKD')
      .replace(/\p{Mn}/gu, '')
      .toLowerCase()
      .replace(/[^a-z0-9]+/g, '-')
      .replace(/^-+|-+$/g, '') || 'project'
  return label.slice(0, 63 - suffix.length).replace(/-+$/, '') + suffix
}

// A project's state, apart from its services: being deleted, with why the latest try failed
export function projectState(p: Project): State | undefined {
  if (!p.deleting) return undefined
  return { tone: p.problem ? 'warning' : 'busy', label: 'Deleting', detail: p.problem, about: 'run' }
}
