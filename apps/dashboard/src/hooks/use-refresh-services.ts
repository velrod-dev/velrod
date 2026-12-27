import { useQueryClient } from '@tanstack/react-query'
import {
  getGetServiceQueryKey,
  getListAllServicesQueryKey,
  getListReleasesQueryKey,
  getListServiceEventsQueryKey,
  getListServicesQueryKey,
  getListSharedVariablesQueryKey,
  getListVariablesQueryKey,
  getListVolumesQueryKey,
} from '@/api/api.gen'

/**
 * Reads the project's services again after something changed them, wherever they show, and with a service's ID,
 * everything else that shows of it too.
 */
export function useRefreshServices(projectId: string) {
  const queryClient = useQueryClient()
  return (serviceId?: string) => {
    const keys: (readonly string[])[] = [
      getListServicesQueryKey(projectId),
      getListAllServicesQueryKey(),
      getListVolumesQueryKey(),
      getListSharedVariablesQueryKey(projectId),
    ]
    if (serviceId) {
      keys.push(
        getGetServiceQueryKey(serviceId),
        getListReleasesQueryKey(serviceId),
        getListServiceEventsQueryKey(serviceId),
        getListVariablesQueryKey(serviceId),
      )
    }
    for (const queryKey of keys) void queryClient.invalidateQueries({ queryKey })
  }
}
