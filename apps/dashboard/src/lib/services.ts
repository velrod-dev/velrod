import { queryOptions } from '@tanstack/react-query'
import {
  getGetReleaseQueryKey,
  getGetServiceQueryKey,
  getListAllServicesQueryKey,
  getListReleasesQueryKey,
  getListServiceEventsQueryKey,
  getListServicesQueryKey,
  getRelease,
  getService,
  listAllServices,
  listReleases,
  listServiceEvents,
  listServices,
  type Release,
  type ReleaseStatus,
  type Replica,
  type ClusterSummary,
  type Project,
  type Service,
  type WorkloadMetrics,
} from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { plural } from '@/lib/clusters'
import { domainBusy } from '@/lib/domains'
import { ago } from '@/lib/format'
import { validateLogSearch, type LogSearch } from '@/lib/logs'
import type { Concern, State } from '@/lib/states'
import { shared } from '@/lib/variables'

export const servicesQuery = (projectId: string) =>
  queryOptions({
    queryKey: getListServicesQueryKey(projectId),
    queryFn: async ({ signal }) => successData(await listServices(projectId, { signal })).items,
  })

// Every project's services, which pages showing many projects at once share
export const allServicesQuery = () =>
  queryOptions({
    queryKey: getListAllServicesQueryKey(),
    queryFn: async ({ signal }) => successData(await listAllServices({ signal })).items,
  })

export const serviceQuery = (serviceId: string) =>
  queryOptions({
    queryKey: getGetServiceQueryKey(serviceId),
    queryFn: async ({ signal }) => successData(await getService(serviceId, { signal })),
  })

export const releasesQuery = (serviceId: string) =>
  queryOptions({
    queryKey: getListReleasesQueryKey(serviceId),
    queryFn: async ({ signal }) => successData(await listReleases(serviceId, { signal })).items,
  })

export const serviceEventsQuery = (serviceId: string) =>
  queryOptions({
    queryKey: getListServiceEventsQueryKey(serviceId),
    queryFn: async ({ signal }) => successData(await listServiceEvents(serviceId, { signal })).items,
  })

export const releaseQuery = (releaseId: string) =>
  queryOptions({
    queryKey: getGetReleaseQueryKey(releaseId),
    queryFn: async ({ signal }) => successData(await getRelease(releaseId, { signal })),
  })

// How many of a service's releases that went live the server keeps, the live one among them
export const releasesKept = 10

// The statuses a release's deploy ends at
export const releaseEnds: ReleaseStatus[] = ['live', 'failed', 'cancelled', 'superseded', 'replaced']
export const releaseOver = (r: Release) => releaseEnds.includes(r.status)

// The node whose disk the volumes its live release mounts are on, the only one that can run it
const holderOf = (s: Service) => s.volumes.find((v) => v.nodeName && s.live?.settings.mounts?.some((m) => m.volumeId === v.id))?.nodeName

// Whether Velrod is at work on the service, so its pages ask again as often as they do while a run goes
export const serviceBusy = (s: Service) =>
  s.deleting || (s.latest !== undefined && !releaseOver(s.latest)) || (s.live !== undefined && s.domains.some(domainBusy))

// Past this, what Velrod last read of a service's replicas counts as out of date: it reads them as they change, and
// marks them read every minute while it can
const staleAfter = 3 * 60_000

// What a replica's reason says of it, in words, for the reasons a service's replicas fail by most
const reasonWords: Record<string, string> = {
  CrashLoopBackOff: 'Crashed',
  Error: 'Crashed',
  ImagePullBackOff: "Can't pull its image",
  ErrImagePull: "Can't pull its image",
  OOMKilled: 'Out of memory',
  CreateContainerConfigError: "Can't start",
  CreateContainerError: "Can't start",
  RunContainerError: "Can't start",
}

// Why its replicas aren't ready, as the first of them that says
function notReady(replicas: Replica[], holder?: string) {
  if (replicas.length === 0) return { label: 'No replicas', reason: undefined }
  const failing = replicas.find((r) => !r.ready && r.reason)
  if (failing?.reason) return { label: reasonWords[failing.reason] ?? 'Not ready', reason: failing.reason }
  if (replicas.some((r) => !r.node)) return { label: `Waiting for ${holder ?? 'a node'}`, reason: undefined }
  return { label: 'Not ready', reason: undefined }
}

const ofRun = (tone: State['tone'], label: string, detail?: string): State => ({ tone, label, detail, about: 'run' })
const ofReading = (tone: State['tone'], label: string, detail?: string): State => ({ tone, label, detail, about: 'reading' })

// How a service's live release runs, by its replicas as Velrod last read them
function liveState(s: Service, now: number): State {
  const { live, status } = s
  if (stopped(s)) return ofRun('idle', 'Stopped')
  if (!status) return ofReading('idle', 'Not read yet')
  if (now - Date.parse(status.readAt) > staleAfter) {
    return ofReading('bad', "Can't read it", `Velrod last read its replicas ${ago(status.readAt, now)}.`)
  }
  if (status.ready >= status.desired) return ofReading('ok', 'Running')
  const holder = holderOf(s)
  const why = notReady(status.replicas, holder)
  const detail = why.reason
    ? `Kubernetes says ${why.reason}.`
    : status.replicas.length === 0
      ? `The cluster has none of its replicas. If someone deleted them there, deploy v${live?.number} again to bring them back.`
      : holder && status.replicas.some((r) => !r.node)
        ? `Its data is on ${holder}, so no other node can run it. It starts once ${holder} is up and takes workloads.`
        : holder
          ? `Its data is on ${holder}, so if that's down, it's back once ${holder} is.`
          : undefined
  if (status.ready === 0) return ofReading('bad', why.label, detail)
  return ofReading('warning', `${status.ready} of ${status.desired} ready`, detail)
}

/**
 * How a service is, in a word or two: being deleted or deployed first, then its replicas as Velrod last read them, and
 * once they run as they should, whether its latest deploy failed. A run's state is seen to on its Releases tab, and a
 * reading's on its Overview.
 */
export function serviceState(s: Service, now = Date.now()): State {
  const { live, latest } = s
  if (s.deleting) return ofRun(s.problem ? 'warning' : 'busy', 'Deleting', s.problem)
  if (latest && !releaseOver(latest)) {
    return ofRun('busy', latest.cancelledBy ? `Cancelling v${latest.number}` : `Deploying v${latest.number}`)
  }
  if (!live) {
    return latest?.status === 'failed'
      ? ofRun('bad', `v${latest.number} failed`, latest.reason)
      : ofRun('idle', 'Not deployed')
  }
  const state = liveState(s, now)
  return state.tone === 'ok' && latest?.status === 'failed' && latest.number > live.number
    ? ofRun('warning', `v${latest.number} failed, v${live.number} runs`, latest.reason)
    : state
}

// What a service's replicas run with: its live release's settings, or its draft's until it has one
export const runningSettings = (s: Pick<Service, 'settings' | 'live'>) => s.live?.settings ?? s.settings

// Whether none of a service's replicas run on purpose: someone stopped it, or its live release runs none
export const stopped = (s: Service) => s.stopped || s.live?.settings.replicas === 0

// What a service's image is, by its name, for the glyph it shows: never a brand's logo, which many images' are
export type ServiceKind = 'database' | 'cache' | 'queue' | 'search' | 'web' | 'worker' | 'app'

const kindsByName: [RegExp, ServiceKind][] = [
  [/(postgres|mysql|mariadb|mongo|cockroach|clickhouse|cassandra|scylla|couchdb|timescale|influx|questdb)/, 'database'],
  [/(redis|valkey|memcached|keydb|dragonfly)/, 'cache'],
  [/(rabbitmq|nats|kafka|redpanda|activemq|mosquitto|emqx)/, 'queue'],
  [/(elasticsearch|opensearch|meilisearch|typesense|solr)/, 'search'],
  [/(nginx|caddy|httpd|apache|traefik|envoy|haproxy|varnish)/, 'web'],
]

// What the service is, from its image, or a worker when it listens on no port
export function serviceKind(s: Pick<Service, 'settings' | 'live'>): ServiceKind {
  const { image, ports } = runningSettings(s)
  const name = repositoryName(image)
  return kindsByName.find(([pattern]) => pattern.test(name))?.[1] ?? (ports.length === 0 ? 'worker' : 'app')
}

// The image's own name, without its registry, tag or digest: postgres for docker.io/library/postgres:17
function repositoryName(image: string) {
  const path = image.split('@')[0].split('/').at(-1) ?? ''
  return path.split(':')[0].toLowerCase()
}

// An image as people read it: as typed, without Docker Hub's prefixes or the digest it was pinned to
export function shortImage(image: string) {
  return image
    .split('@')[0]
    .replace(/^(docker\.io|index\.docker\.io)\//, '')
    .replace(/^library\//, '')
}

// Each project's services, by project
export function servicesByProject(services: Service[]) {
  const byProject = new Map<string, Service[]>()
  for (const s of services) byProject.set(s.projectId, [...(byProject.get(s.projectId) ?? []), s])
  return byProject
}

// Where the project's other services reach it: its hostname, with its first port
export function privateAddress(s: Service) {
  const port = runningSettings(s).ports[0]?.number
  return port ? `${s.hostname}:${port}` : undefined
}

/**
 * How a group of services runs: those running out of those meant to, with those stopped on purpose apart, as in "4 of
 * 5 running, 1 stopped". Services being deleted count for neither.
 */
export function runningCount(services: Service[], now = Date.now()) {
  const counted = services.filter((s) => !s.deleting)
  const idle = counted.filter((s) => s.live && stopped(s)).length
  const meant = counted.length - idle
  const running = counted.filter((s) => s.live && liveState(s, now).tone === 'ok').length
  const text = meant > 0 ? `${running} of ${meant} running` : 'None running'
  return { running, meant, stopped: idle, text: idle > 0 ? `${text}, ${idle} stopped` : text }
}

// A release in a few words, as "v13, 3 minutes ago"
export const releaseSummary = (r: Release, now = Date.now()) => `v${r.number}, ${ago(r.createdAt, now)}`

const releaseLabels: Record<ReleaseStatus, string> = {
  queued: 'Queued',
  deploying: 'Deploying',
  live: 'Live',
  failed: 'Failed',
  cancelled: 'Cancelled',
  superseded: 'Skipped',
  replaced: 'Replaced',
}

// A release's status as a state, with why it failed
export function releaseState(r: Release): State {
  const tone = { queued: 'busy', deploying: 'busy', live: 'ok', failed: 'bad', cancelled: 'idle', superseded: 'idle', replaced: 'idle' } as const
  const detail = {
    superseded: 'A newer release was asked for before this one ran.',
    replaced: 'A newer release went live in its place.',
    cancelled: r.cancelledBy ? `${r.cancelledBy} cancelled it.` : 'Someone cancelled it.',
  }[r.status as string]
  // Asked to stop, it's still deploying until it reaches its next step
  if (r.cancelledBy && !releaseOver(r)) return ofRun('busy', 'Cancelling', `${r.cancelledBy} cancelled it; it stops at its next step.`)
  return ofRun(tone[r.status], releaseLabels[r.status], detail ?? r.reason)
}

// The services whose draft differs from what's deployed, which Deploy changes deploys
export const stagedServices = (services: Service[]) => services.filter((s) => s.staged && !s.deleting)

// The project's services whose variables refer to the service
export const usersOf = (s: Service, services: Service[]) => services.filter((o) => !o.deleting && o.uses.includes(s.id))

export const replicasText = (n: number) => plural(n, 'replica', 'replicas')

// The hostname a service named name gets, as the server makes it: the name as a DNS label that starts with a letter,
// short enough for what Kubernetes adds to it, and not what references have for the project's own variables
export function hostnameFor(name: string) {
  let label = name
    .normalize('NFKD')
    .replace(/\p{Mn}/gu, '')
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+|-+$/g, '')
  if (label === '' || /^[0-9]/.test(label) || label === shared) label = `service-${label}`.replace(/-+$/, '')
  return label.slice(0, 52).replace(/-+$/, '')
}

// What a new service can start from
const newServiceFrom = ['image', 'empty'] as const
export type NewServiceFrom = (typeof newServiceFrom)[number]

// The service panel's tabs, in order, for a new service as for one that's there
export const serviceTabs = ['overview', 'releases', 'metrics', 'logs', 'variables', 'volumes', 'settings'] as const
export type ServiceTab = (typeof serviceTabs)[number]

/**
 * What a project's page keeps in its URL, so an open service is a link to share: the service, its tab, the release
 * whose log shows, and that log's filter and wrapping.
 */
export type ProjectSearch = Pick<LogSearch, 'filter' | 'wrap'> & {
  // Adding a service, in the panel beside the canvas, in place of an open one: from an image, or with none yet
  add?: NewServiceFrom
  service?: string
  tab?: ServiceTab
  release?: string
}

export function validateProjectSearch(search: Record<string, unknown>): ProjectSearch {
  const { filter, wrap } = validateLogSearch(search)
  const service = typeof search.service === 'string' ? search.service : undefined
  const add = service ? undefined : newServiceFrom.find((f) => f === search.add)
  return {
    add,
    service,
    tab: service || add ? serviceTabs.find((t) => t === search.tab) : undefined,
    release: service && typeof search.release === 'string' ? search.release : undefined,
    filter,
    wrap,
  }
}

// The services that need attention, each with its project and the cluster that runs it, in the projects' order
export function serviceConcerns(services: Service[], projects: Project[], clusters: ClusterSummary[]): Concern[] {
  const byProject = servicesByProject(services)
  return projects.flatMap((p) => {
    const cluster = clusters.find((c) => c.id === p.environment.clusterId)
    if (!cluster || p.deleting) return []
    return (byProject.get(p.id) ?? []).flatMap((s): Concern[] => {
      const state = serviceState(s)
      if (state.tone !== 'bad' && state.tone !== 'warning') return []
      return [{ state, cluster, service: { id: s.id, name: s.name, projectId: p.id, projectName: p.name } }]
    })
  })
}

// What runs a service among the cluster's workloads: a Deployment, or with volumes a StatefulSet, which Velrod names by its hostname in its project's namespace
export const usageOf = (metrics: WorkloadMetrics | undefined, namespace: string, s: Service) =>
  metrics?.workloads.find((w) => w.kind !== 'DaemonSet' && w.namespace === namespace && w.name === s.hostname)

// Its replicas' restarts together, as Velrod last read them
export const restartsOf = (s: Service) => s.status?.replicas.reduce((n, r) => n + (r.restarts ?? 0), 0) ?? 0
