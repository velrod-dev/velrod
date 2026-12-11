import { queryOptions } from '@tanstack/react-query'
import { getLatestUpgrade, getUpgradePlan, type UpgradePlan, type UpgradeRun } from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'
import type { RunStatus } from '@/hooks/use-run-log'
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

// What a screen reader hears as an upgrade moves on
export function upgradeMessage(run: UpgradeRun, status: RunStatus) {
  if (status === 'queued') return "Waiting for Velrod's worker to start the upgrade."
  if (status === 'running') return `Upgrading to Kubernetes ${release(run.toRelease)}.`
  if (status === 'failed') return `The upgrade stopped. ${run.error ?? ''}`
  return `Upgrade finished: every node runs Kubernetes ${release(run.toRelease)}.`
}
