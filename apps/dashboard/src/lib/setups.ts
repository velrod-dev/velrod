import { queryOptions } from '@tanstack/react-query'
import { getLatestNodeSetup, getLatestSetup, type Cluster, type SetupRun } from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'

// How often a run that's waiting or running is read again, so its table shows where each node is
export const runPoll = 3000

// Reads the run again while it waits or runs; its log's end reads it once more
export const pollWhileActive = (query: { state: { data?: { status: string } | null } }) =>
  query.state.data?.status === 'queued' || query.state.data?.status === 'running' ? runPoll : false

// Its own key, since it holds the setup itself, or null for a cluster that was never set up
export const latestSetupQuery = (clusterId: string) =>
  queryOptions({
    queryKey: ['setup-runs', 'latest', clusterId] as const,
    refetchInterval: pollWhileActive,
    queryFn: async ({ signal }): Promise<SetupRun | null> => {
      try {
        return successData(await getLatestSetup(clusterId, { signal }))
      } catch (err) {
        if (err instanceof ApiError && err.status === 404) return null
        throw err
      }
    },
  })

// The latest setup of a node's own, as it joins a cluster that's set up, or null if it has none
export const latestNodeSetupQuery = (nodeId: string) =>
  queryOptions({
    queryKey: ['setup-runs', 'latest-of-node', nodeId] as const,
    refetchInterval: pollWhileActive,
    queryFn: async ({ signal }): Promise<SetupRun | null> => {
      try {
        return successData(await getLatestNodeSetup(nodeId, { signal }))
      } catch (err) {
        if (err instanceof ApiError && err.status === 404) return null
        throw err
      }
    },
  })

// What setup does to install the cluster's container runtime on a node, as the server does it
export function runtimeSteps(cluster: Cluster) {
  const version = cluster.kubernetesVersion
  return cluster.containerRuntime === 'cri-o'
    ? [
        `Adds the CRI-O project's apt repository for Kubernetes ${version}, unless it's there already.`,
        `Installs CRI-O ${version} from it, which uses the systemd cgroup driver as it comes, and turns it on, now and at boot.`,
      ]
    : [
        "Removes the distribution's containerd and runc, and Docker's containerd.io, where they're installed.",
        "Downloads the latest releases of containerd and runc from their projects on GitHub, checks them against their published SHA-256 sums, and installs them under /usr/local, as containerd's guide does.",
        "Writes containerd's default config, with its CRI service on and the systemd cgroup driver, and starts it with the systemd unit from its release, now and at boot.",
      ]
}
