import type { QueryKey } from '@tanstack/react-query'
import {
  getGetNodeQueryKey,
  getListAppliedFixesQueryKey,
  getListNodeAppliedFixesQueryKey,
  listAppliedFixes,
  listNodeAppliedFixes,
  startChecksRollback,
  startNodeChecksRollback,
  type AppliedFixList,
  type Cluster,
  type Node,
  type Rollback,
} from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { latestNodePrecheckQuery, latestPrecheckQuery } from '@/lib/prechecks'
import { latestNodeRollbackQuery, latestRollbackQuery } from '@/lib/rollbacks'
import { latestSetupQuery } from '@/lib/setups'

/**
 * What a page's checks and their rollbacks cover: the whole cluster, or one node joining it once it's set up, with the
 * queries and calls that differ between them, so the components they share needn't ask which.
 */
export type RunScope = {
  // The node alone, as it joins a cluster that's set up; none for the whole cluster
  node?: Node
  // The nodes the runs cover
  nodes: Node[]
  latestChecks: QueryKey
  latestRollback: QueryKey
  // What a conflict may mean changed since the page last looked, which it catches up with
  stale: QueryKey[]
  appliedFixes: { queryKey: QueryKey; queryFn: (context: { signal: AbortSignal }) => Promise<AppliedFixList> }
  startChecksRollback: (undoFixes: boolean) => Promise<Rollback>
}

export function clusterScope(cluster: Cluster): RunScope {
  return {
    nodes: cluster.nodes,
    latestChecks: latestPrecheckQuery(cluster.id).queryKey,
    latestRollback: latestRollbackQuery(cluster.id).queryKey,
    stale: [latestPrecheckQuery(cluster.id).queryKey, latestSetupQuery(cluster.id).queryKey, latestRollbackQuery(cluster.id).queryKey],
    appliedFixes: {
      queryKey: getListAppliedFixesQueryKey(cluster.id),
      queryFn: ({ signal }) => listAppliedFixes(cluster.id, { signal }).then(successData),
    },
    startChecksRollback: (undoFixes) => startChecksRollback(cluster.id, { undoFixes }).then(successData),
  }
}

export function nodeScope(node: Node): RunScope {
  return {
    node,
    nodes: [node],
    latestChecks: latestNodePrecheckQuery(node.id).queryKey,
    latestRollback: latestNodeRollbackQuery(node.id).queryKey,
    stale: [latestNodePrecheckQuery(node.id).queryKey, latestNodeRollbackQuery(node.id).queryKey, getGetNodeQueryKey(node.id)],
    appliedFixes: {
      queryKey: getListNodeAppliedFixesQueryKey(node.id),
      queryFn: ({ signal }) => listNodeAppliedFixes(node.id, { signal }).then(successData),
    },
    startChecksRollback: (undoFixes) => startNodeChecksRollback(node.id, { undoFixes }).then(successData),
  }
}
