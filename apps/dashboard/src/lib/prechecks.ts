import { queryOptions } from '@tanstack/react-query'
import { getLatestPrecheck, type PrecheckResult, type PrecheckRun, type PrecheckRunStatus } from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'

// Its own key, since it holds the run itself, or null for a cluster that was never checked
export const latestPrecheckQuery = (clusterId: string) =>
  queryOptions({
    queryKey: ['precheck-runs', 'latest', clusterId] as const,
    queryFn: async ({ signal }): Promise<PrecheckRun | null> => {
      try {
        return successData(await getLatestPrecheck(clusterId, { signal }))
      } catch (err) {
        if (err instanceof ApiError && err.status === 404) return null
        throw err
      }
    },
  })

export const isFinished = (status: PrecheckRunStatus | undefined) => status === 'done' || status === 'failed'

export type Tally = { passed: number; warnings: number; failed: number }

export function tally(results: Pick<PrecheckResult, 'status'>[]): Tally {
  const t = { passed: 0, warnings: 0, failed: 0 }
  for (const r of results) {
    if (r.status === 'passed') t.passed++
    else if (r.status === 'warning') t.warnings++
    else t.failed++
  }
  return t
}
