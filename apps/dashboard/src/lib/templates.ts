import { queryOptions } from '@tanstack/react-query'
import { getListTemplatesQueryKey, listTemplates, revealConnection, type Service } from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { hostnameFor } from '@/lib/services'

// The databases a project can add, which change only with Velrod itself
export const databasesQuery = () =>
  queryOptions({
    queryKey: getListTemplatesQueryKey({ category: 'databases' }),
    queryFn: async ({ signal }) => successData(await listTemplates({ category: 'databases' }, { signal })).items,
    staleTime: Infinity,
  })

// How to connect to a database, its password included. It's kept only while it shows, and read again once what runs changes
export const connectionQuery = (s: Service) =>
  queryOptions({
    queryKey: ['connection', s.id, s.live?.id],
    queryFn: async ({ signal }) => successData(await revealConnection(s.id, { signal })),
    gcTime: 0,
  })

// The first name like it that no service of the project has, nor the address it makes, as the server picks one
export function freeName(name: string, services: Service[]) {
  const taken = (n: string) => services.some((s) => s.name.toLowerCase() === n.toLowerCase() || s.hostname === hostnameFor(n))
  let free = name
  for (let n = 2; taken(free); n++) free = `${name} ${n}`
  return free
}
