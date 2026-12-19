import type { NodeSummary } from '@/api/api.gen'
import { coresUnit, formatBytes, formatCores, ofTotal } from '@/lib/format'
import { fullest } from '@/lib/states'

// What a node uses now, as lists of nodes show it, each against its whole: a share to compare down the list, over the
// amounts. Only a reading from the last few reads counts as now, so a node Velrod can't read shows none.
export type Usage = { used: number; total?: number; text: string; warns: boolean }

// The share of its whole a usage is, which lists sort by; none when the whole isn't known
export const usageShare = (u: Usage | undefined) => (u?.total ? u.used / u.total : undefined)

export function cpuUsage({ latest, health }: NodeSummary): Usage | undefined {
  if (latest?.cpuCores === undefined) return undefined
  const total = health.kubernetes?.capacity.cpuCores
  return { used: latest.cpuCores, total, text: ofTotal(latest.cpuCores, total, formatCores, coresUnit), warns: false }
}

// Its working set of all the memory it has: that with what's available, as the node page counts it, or else its capacity
export function memoryUsage({ latest, health }: NodeSummary): Usage | undefined {
  const used = latest?.memoryWorkingSet
  if (used === undefined) return undefined
  const available = latest?.memoryAvailable
  const total = available !== undefined ? used + available : health.kubernetes?.capacity.memory
  return { used, total, text: ofTotal(used, total, formatBytes), warns: true }
}

// Its fullest local filesystem, named unless it's the root one
export function diskUsage({ latest, health }: NodeSummary): Usage | undefined {
  const f = latest ? fullest(health.filesystems) : undefined
  if (!f) return undefined
  return { used: f.used, total: f.size, text: `${ofTotal(f.used, f.size, formatBytes)}${f.path === '/' ? '' : ` on ${f.path}`}`, warns: true }
}
