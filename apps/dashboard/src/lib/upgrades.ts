import { queryOptions } from '@tanstack/react-query'
import { getLatestUpgrade, getUpgradePlan, type UpgradePlan, type UpgradeRun } from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'
import { pollWhileActive } from '@/lib/setups'

// The cluster's latest upgrade, or null if it was never upgraded, or its last upgrade was rolled back
export const latestUpgradeQuery = (clusterId: string) =>
  queryOptions({
    queryKey: ['upgrades', 'latest', clusterId] as const,
    refetchInterval: pollWhileActive,
    queryFn: async ({ signal }): Promise<UpgradeRun | null> => {
      try {
        return successData(await getLatestUpgrade(clusterId, { signal }))
      } catch (err) {
        if (err instanceof ApiError && err.status === 404) return null
        throw err
      }
    },
  })

// What upgrading the cluster would do. The server reads it from every node over SSH, which takes a second or more,
// so it's kept for a few minutes rather than read again each time the page shows it
export const upgradePlanQuery = (clusterId: string) =>
  queryOptions({
    queryKey: ['upgrades', 'plan', clusterId] as const,
    queryFn: async ({ signal }): Promise<UpgradePlan> => successData(await getUpgradePlan(clusterId, { signal })),
    staleTime: 5 * 60_000,
    refetchOnWindowFocus: false,
  })

// A release as the person reads it, without the v the API writes, like 1.37.4
export const release = (r: string) => r.replace(/^v/, '')
