import { queryOptions } from '@tanstack/react-query'
import {
  getGetVolumeOptionsQueryKey,
  getListVolumesQueryKey,
  getVolumeOptions,
  listVolumes,
  type NewVolume,
  type Service,
  type Volume,
  type VolumeNode,
} from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { formatBytes, nameList } from '@/lib/format'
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

// Where the service mounts the volume: in its live release, in the one on its way, if any, and in its draft. While any
// does, it's used, and the server won't delete it
export function mountsOf(s: Service, v: Volume) {
  const at = (r?: Pick<Service, 'settings'>) => r?.settings.mounts?.find((m) => m.volumeId === v.id)?.path
  const coming = s.latest && !releaseOver(s.latest) ? s.latest : undefined
  const paths = { live: at(s.live), coming: at(coming), draft: at(s) }
  return { ...paths, release: coming?.number, used: Object.values(paths).some(Boolean) }
}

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
  const path = text('path')
  switch ((text('place') || 'node') as VolumePlace) {
    case 'class':
      return { path, storageClass: text('storageClass'), sizeGiB: Number(text('sizeGiB')) }
    case 'kept':
      return { path, volumeId: text('volumeId') }
    default:
      return { path, nodeId: text('nodeId') || undefined }
  }
}

// What each field's server message continues
export const volumeLabels = (prefix = ''): Record<string, string> => ({
  [`${prefix}path`]: 'The folder',
  [`${prefix}volumeId`]: 'The volume',
  [`${prefix}nodeId`]: 'The node',
  [`${prefix}storageClass`]: 'The storage class',
  [`${prefix}sizeGiB`]: 'The size',
})
