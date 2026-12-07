import { queryOptions } from '@tanstack/react-query'
import {
  getLatestNodePrecheck,
  getLatestPrecheck,
  type Cluster,
  type PrecheckResult,
  type PrecheckRun,
  type PrecheckRunStatus,
} from '@/api/api.gen'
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

// The latest run of a node's own checks, as it joins a cluster that's set up, or null if it has none
export const latestNodePrecheckQuery = (nodeId: string) =>
  queryOptions({
    queryKey: ['precheck-runs', 'latest-of-node', nodeId] as const,
    queryFn: async ({ signal }): Promise<PrecheckRun | null> => {
      try {
        return successData(await getLatestNodePrecheck(nodeId, { signal }))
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

export type NodeIssues = { nodeId: string; name: string; issues: PrecheckResult[] }

// The warnings and failures of each node, in the run's order; nodes without any are left out
export function issuesByNode(cluster: Cluster, run: PrecheckRun): NodeIssues[] {
  const names = new Map(cluster.nodes.map((n) => [n.id, n.name]))
  return run.nodes
    .map((n) => ({ nodeId: n.nodeId, name: names.get(n.nodeId) ?? 'node', issues: n.results.filter((r) => r.status !== 'passed') }))
    .filter((n) => n.issues.length > 0)
}
