import { keepPreviousData, queryOptions } from '@tanstack/react-query'
import {
  getGetVolumeHistoryQueryKey,
  getGetVolumeOptionsQueryKey,
  getListVolumesQueryKey,
  getVolumeHistory,
  getVolumeOptions,
  listVolumes,
  type NewVolume,
  type Service,
  type TemplateVolume,
  type Volume,
  type VolumeNode,
  type VolumeReading,
  VolumeRange,
} from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { formatBytes, nameList } from '@/lib/format'
import type { ChartRow } from '@/lib/metrics'
import { releaseOver } from '@/lib/services'

export const volumesQuery = () =>
  queryOptions({
    queryKey: getListVolumesQueryKey(),
    queryFn: async ({ signal }) => successData(await listVolumes({ signal })).items,
  })

// Those with data on the cluster, which rolling its setup back deletes. While they aren't known, what asks says so all the same
export const clusterVolumesQuery = (clusterId: string) => ({
  ...volumesQuery(),
  select: (list: Volume[]) => list.filter((v) => v.clusterId === clusterId && v.made),
})

// Where a project's volumes can go, read from its cluster each time it's asked, which takes a second or two
export const volumeOptionsQuery = (projectId: string) =>
  queryOptions({
    queryKey: getGetVolumeOptionsQueryKey(projectId),
    queryFn: async ({ signal }) => successData(await getVolumeOptions(projectId, { signal })),
    staleTime: 30_000,
  })

const minute = 60_000
export const volumeRanges = Object.values(VolumeRange)

// What a volume held over a range, asked for again as Velrod reads it, every few minutes. The last one shows until then
export const volumeHistoryQuery = (v: Volume, range: VolumeRange) =>
  queryOptions({
    queryKey: [...getGetVolumeHistoryQueryKey(v.id, { range }), v.readAt],
    queryFn: async ({ signal }) => successData(await getVolumeHistory(v.id, { range }, { signal })),
    placeholderData: keepPreviousData,
    enabled: v.readAt !== undefined,
    // What it holds now shows meanwhile
    refetchInterval: (query) => (query.state.status === 'error' ? minute : false),
  })

const rangeLength: Record<VolumeRange, number> = { '1h': 60 * minute, '6h': 360 * minute, '24h': 1440 * minute, '7d': 10_080 * minute }

/**
 * A chart's rows of what a volume held over a whole range, up to now. Before its first reading there the line is flat, at what
 * that was, and without any, as for a new volume, at what it holds now. A row with nothing breaks the line where Velrod missed
 * a few readings, as while it was stopped.
 */
export function historyRows(used: number, range: VolumeRange, readings: VolumeReading[], now = Date.now()) {
  const step = (range === '7d' ? 60 : 10) * minute
  const from = now - rangeLength[range]
  const rows: ChartRow[] = [{ t: from, used: readings[0]?.usedBytes ?? used }]
  readings.forEach((r, i) => {
    const t = Date.parse(r.time)
    if (t <= from) return
    if (i > 0 && t - rows.at(-1)!.t > 3 * step) rows.push({ t: rows.at(-1)!.t + step })
    rows.push({ t, used: r.usedBytes })
  })
  rows.push({ t: now, used })
  return { rows, from, step }
}

// Where the service mounts the volume: in its live release, in the one on its way, if any, and in its draft. While any
// does, it's used, and the server won't delete it
export function mountsOf(s: Service, v: Volume) {
  const at = (r?: Pick<Service, 'settings'>) => r?.settings.mounts?.find((m) => m.volumeId === v.id)?.path
  const coming = s.latest && !releaseOver(s.latest) ? s.latest : undefined
  const paths = { live: at(s.live), coming: at(coming), draft: at(s) }
  return { ...paths, release: coming?.number, used: Object.values(paths).some(Boolean) }
}

// A node a service runs on, and no other, as its volumes are on that node's disk
export type TiedNode = { id: string; name: string }

// The node whose disk the volumes the service mounts are on, all on one, or none before a deploy picked it
export function tiedNode(s: Service): TiedNode | undefined {
  const v = s.volumes.find((o) => o.nodeId && !o.deleting && mountsOf(s, o).used)
  return v?.nodeId ? { id: v.nodeId, name: v.nodeName ?? 'its node' } : undefined
}

// Where a service's settings have that node, to move the service to another
export const nodeSection = { id: 'settings-node', title: 'Node' }

// The release that's moving the service's volumes to another node, if one is and they aren't there yet
export const comingMove = (s: Service) =>
  s.latest?.moveTo && !releaseOver(s.latest) && s.volumes.some((v) => v.nodeName && v.nodeName !== s.latest?.moveTo) ? s.latest : undefined

// Where the service is moving to, with its volumes, or will with the next deploy, as a sentence, or nothing
export function moveText(s: Service) {
  const coming = comingMove(s)
  if (coming) return `Moving to ${coming.moveTo}.`
  return s.moveTo ? `Moves to ${s.moveTo} on the next deploy.` : undefined
}

// The ID of a volume's card on its service's Volumes tab, for a link to it
export const volumeSection = (v: Volume) => `volume-${v.id}`

// The most a service can have, those it doesn't mount now among them
export const maxVolumes = 5

// Whether the service's one replica uses volumes, or will once its draft is deployed, so each deploy stops it for a moment
export const mountsVolumes = (s: Service) => [s.settings, s.live?.settings].some((settings) => (settings?.mounts ?? []).length > 0)

// Where its data is, as "on worker-2's disk"
export function whereIs(v: Volume) {
  if (v.storageClass) return `on a ${v.sizeGiB} GiB disk of ${v.storageClass}`
  return v.nodeName ? `on ${v.nodeName}'s disk` : 'on the node with the most free disk, which its first deploy picks'
}

// What it holds, as Velrod last read it
export function holds(v: Volume) {
  if (v.usedBytes === undefined) return v.made ? 'Not read yet' : 'Nothing yet'
  return v.capacityBytes ? `${formatBytes(v.usedBytes)} of ${formatBytes(v.capacityBytes)}` : formatBytes(v.usedBytes)
}

// How much a volume holds, or why it isn't known, in a word or two
export function heldBy(s: Service, v: Volume) {
  if (v.deleting) return 'Deleting'
  if (!mountsOf(s, v).used) return 'Not mounted'
  if (v.usedBytes !== undefined) return formatBytes(v.usedBytes)
  return v.made ? 'Not read yet' : 'New'
}

// Volumes with what each holds, as "Postgres data (1.2 GiB) and Web data"
export const volumeNames = (list: Volume[]) =>
  nameList(list.map((v) => (v.usedBytes === undefined ? v.name : `${v.name} (${formatBytes(v.usedBytes)})`)))

// A node as an option for a volume, with what's free there, or why it can't go there
export function nodeOption(n: VolumeNode) {
  if (n.problem) return `${n.name}, which ${n.problem}`
  return n.freeBytes === undefined ? n.name : `${n.name}, ${formatBytes(n.freeBytes)} free`
}

// Where a new volume goes: a folder on a node's disk, a storage class's disk, or one the project kept
export type VolumePlace = 'node' | 'class' | 'kept'

// The one volume a new service's form gives it, as the API names its fields
export const newServiceVolume = 'volumes[0].'

// The volume a form's fields, named with the prefix, ask for
export function newVolumeOf(values: FormData, prefix = ''): NewVolume {
  const text = (name: string) => String(values.get(prefix + name) ?? '').trim()
  return { path: text('path'), ...(text('place') === 'kept' ? { volumeId: text('volumeId') } : volumePlaceOf(values, prefix)) }
}

// Where those fields put a new one
export function volumePlaceOf(values: FormData, prefix = ''): TemplateVolume {
  const text = (name: string) => String(values.get(prefix + name) ?? '').trim()
  return text('place') === 'class' ? { storageClass: text('storageClass'), sizeGiB: Number(text('sizeGiB')) } : { nodeId: text('nodeId') || undefined }
}

// What each field's server message continues
export const volumeLabels = (prefix = ''): Record<string, string> => ({
  [`${prefix}path`]: 'The mount path',
  [`${prefix}volumeId`]: 'The volume',
  [`${prefix}nodeId`]: 'The node',
  [`${prefix}storageClass`]: 'The storage class',
  [`${prefix}sizeGiB`]: 'The size',
})
