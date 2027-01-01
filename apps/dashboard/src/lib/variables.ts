import { queryOptions } from '@tanstack/react-query'
import {
  getListSharedVariablesQueryKey,
  getListVariablesQueryKey,
  listSharedVariables,
  listVariables,
  type Service,
} from '@/api/api.gen'
import { successData } from '@/api/fetch'

// A service's variables, by name, without their values
export const variablesQuery = (serviceId: string) =>
  queryOptions({
    queryKey: getListVariablesQueryKey(serviceId),
    queryFn: async ({ signal }) => successData(await listVariables(serviceId, { signal })).items,
  })

// The project's own, which its services' refer to
export const sharedVariablesQuery = (projectId: string) =>
  queryOptions({
    queryKey: getListSharedVariablesQueryKey(projectId),
    queryFn: async ({ signal }) => successData(await listSharedVariables(projectId, { signal })).items,
  })

// What references to the project's own variables name in place of a service, so no new service gets it as its hostname
export const shared = 'shared'

// The variables Velrod has for a service, for others and itself to refer to
export const givenVariables = (s: Pick<Service, 'settings' | 'domains' | 'bucket'>) => [
  'VELROD_HOST',
  ...(s.settings.ports.length > 0 ? ['VELROD_PORT'] : []),
  ...(s.domains.length > 0 ? ['VELROD_DOMAIN', ...(s.bucket ? ['PUBLIC_ENDPOINT'] : [])] : []),
]

// A reference as a variable's value has it: to a service's by its hostname, to a shared one, or to one of the service's own
export const reference = (key: string, from?: string) => `\${{${from ? `${from}.` : ''}${key}}}`
