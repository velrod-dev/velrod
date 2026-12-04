import { queryOptions } from '@tanstack/react-query'
import { getLatestSetup, type SetupRun } from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'

// Its own key, since it holds the setup itself, or null for a cluster that was never set up
export const latestSetupQuery = (clusterId: string) =>
  queryOptions({
    queryKey: ['setup-runs', 'latest', clusterId] as const,
    queryFn: async ({ signal }): Promise<SetupRun | null> => {
      try {
        return successData(await getLatestSetup(clusterId, { signal }))
      } catch (err) {
        if (err instanceof ApiError && err.status === 404) return null
        throw err
      }
    },
  })
