import type { NodeSummary } from '@/api/api.gen'
import { plural } from '@/lib/clusters'
import { coresUnit, formatCores } from '@/lib/format'

// What a service can be given, as the server bounds it: CPU in millicores, and memory in MiB
export const cpuRange = [10, 64_000] as const
export const memoryRange = [16, 262_144] as const
export const maxReplicas = 20

// Where the sliders stop: close together where services are small, and further apart as they grow
const cpuStops = [10, 25, 50, 100, 150, 200, 250, 300, 400, 500, 750, 1000, 1500, 2000, 3000, 4000, 6000, 8000, 12_000, 16_000, 24_000, 32_000, 48_000, 64_000]
const memoryStops = [
  16, 32, 64, 128, 192, 256, 384, 512, 768, 1024, 1536, 2048, 3072, 4096, 6144, 8192, 12_288, 16_384, 24_576, 32_768, 49_152, 65_536, 98_304, 131_072,
  196_608, 262_144,
]

// 250 as "250 millicores", and 1500 as "1.5 cores", never rounded, as two that differ have to read so
export function formatCpu(millicores: number) {
  if (millicores === 1000) return '1\u00a0core'
  return millicores > 1000 && millicores % 10 === 0 ? `${formatCores(millicores / 1000)}${coresUnit}` : plural(millicores, 'millicore', 'millicores')
}

// 512 as "512 MiB", and 1536 as "1.5 GiB", as exactly
export const formatMemory = (mib: number) => (mib >= 1024 && mib % 256 === 0 ? `${mib / 1024}\u00a0GiB` : `${mib}\u00a0MiB`)

/** The most of each that any of the nodes has to give, which bounds what a replica can ask for; none until Velrod has read one. */
export function largestNode(nodes: NodeSummary[]) {
  const given = nodes.flatMap((n) => n.health.kubernetes?.allocatable ?? [])
  if (given.length === 0) return undefined
  return {
    cpu: Math.floor(Math.max(...given.map((g) => g.cpuCores)) * 1000),
    memory: Math.floor(Math.max(...given.map((g) => g.memory)) / 2 ** 20),
  }
}
export type NodeSize = NonNullable<ReturnType<typeof largestNode>>

// The stops up to what the largest node can give, with the value as it is wherever it falls, so sliding never rounds it by itself
const upTo = (stops: number[], value: number, most = Infinity) =>
  [...new Set([...stops.filter((s, i) => i < 2 || s <= most), ...(value >= stops[0] && value <= stops.at(-1)! ? [value] : [])])].toSorted((a, b) => a - b)

export const cpuStopsFor = (value: number, node?: NodeSize) => upTo(cpuStops, value, node?.cpu)
export const memoryStopsFor = (value: number, node?: NodeSize) => upTo(memoryStops, value, node?.memory)
export const replicaStops = (most: number) => Array.from({ length: most + 1 }, (_, i) => i)
