import { keepPreviousData, queryOptions } from '@tanstack/react-query'
import { getGateway, getGatewayPlan, type Cluster, type Gateway, type GatewayPlan } from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { lookingUp } from '@/lib/domains'
import { readInterval } from '@/lib/metrics'
import { runPoll } from '@/lib/setups'

// How public traffic reaches the cluster, read again while a run brings it in or changes that, and until its base
// domain's DNS leads there
export const gatewayQuery = (clusterId: string) =>
  queryOptions({
    queryKey: ['gateway', clusterId] as const,
    refetchInterval: (query: { state: { data?: Gateway } }) => {
      const { run, baseDomain } = query.state.data ?? {}
      if (run?.status === 'queued' || run?.status === 'running') return runPoll
      if (!baseDomain || baseDomain.dns?.leads === 'here') return false
      return lookingUp(baseDomain.dns) ? runPoll : readInterval
    },
    queryFn: async ({ signal }): Promise<Gateway> => successData(await getGateway(clusterId, { signal })),
  })

// What bringing it in would do. The server reads it from every node over SSH, which takes a few seconds, so it's kept for
// a few minutes rather than read again each time the page shows it, unless the cluster's version or nodes changed since
export const gatewayPlanQuery = (cluster: Cluster) =>
  queryOptions({
    queryKey: ['gateway', cluster.id, 'plan', cluster.kubernetesVersion, cluster.nodes.map((n) => `${n.id} ${n.status}`)] as const,
    queryFn: async ({ signal }): Promise<GatewayPlan> => successData(await getGatewayPlan(cluster.id, { signal })),
    // So a dialog that's open on it stays
    placeholderData: keepPreviousData,
    staleTime: 5 * 60_000,
    refetchOnWindowFocus: false,
  })

// Whether only the network it's on reaches an IPv4 address: the private ranges, and carriers' own
export function isPrivateAddress(address: string) {
  const [a, b] = address.split('.').map(Number)
  return a === 10 || (a === 172 && b >= 16 && b <= 31) || (a === 192 && b === 168) || (a === 100 && b >= 64 && b <= 127) || (a === 169 && b === 254)
}
