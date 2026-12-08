import { queryOptions } from '@tanstack/react-query'
import { discoverCluster, type ControlPlaneLogin } from '@/api/api.gen'
import { successData } from '@/api/fetch'

/**
 * A cluster as its control plane describes it, read over the login given. Reading changes nothing, so it's a query,
 * and a reload part way through the connect form reads the cluster again rather than lose it.
 */
export const discoveredClusterQuery = (login: ControlPlaneLogin) =>
  queryOptions({
    queryKey: ['discovered-cluster', login] as const,
    queryFn: async ({ signal }) => successData(await discoverCluster(login, { signal })),
    // Each read logs in over SSH and can take up to a minute, so it runs only when asked for
    staleTime: Infinity,
    retry: false,
    refetchOnWindowFocus: false,
  })
