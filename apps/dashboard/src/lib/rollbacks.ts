import { queryOptions } from '@tanstack/react-query'
import { getLatestNodeRollback, getLatestRollback, type Rollback } from '@/api/api.gen'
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

// The latest rollback of a node's own steps, or null if it was never rolled back on its own
export const latestNodeRollbackQuery = (nodeId: string) =>
  queryOptions({
    queryKey: ['rollbacks', 'latest-of-node', nodeId] as const,
    queryFn: async ({ signal }): Promise<Rollback | null> => {
      try {
        return successData(await getLatestNodeRollback(nodeId, { signal }))
      } catch (err) {
        if (err instanceof ApiError && err.status === 404) return null
        throw err
      }
    },
  })
