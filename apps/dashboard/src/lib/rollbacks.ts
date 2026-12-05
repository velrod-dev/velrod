import { queryOptions } from '@tanstack/react-query'
import { getLatestRollback, type Rollback } from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'

// The cluster's latest rollback of its setup, or null if it was never rolled back
export const latestRollbackQuery = (clusterId: string) =>
  queryOptions({
    queryKey: ['rollbacks', 'latest', clusterId] as const,
    queryFn: async ({ signal }): Promise<Rollback | null> => {
      try {
        return successData(await getLatestRollback(clusterId, { signal }))
      } catch (err) {
        if (err instanceof ApiError && err.status === 404) return null
        throw err
      }
    },
  })
