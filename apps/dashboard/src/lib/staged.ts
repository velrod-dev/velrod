import type { Release, Service, ServiceSettings, StagedChange } from '@/api/api.gen'
import { plural } from '@/lib/clusters'
import { releaseOver, stagedServices } from '@/lib/services'
import { formatCpu, formatMemory } from '@/lib/sizes'

// What a service's draft is compared with: its release on the way, or else its live one, none for one never deployed
export const deployedOf = (s: Service): Release | undefined => (s.latest && !releaseOver(s.latest) ? s.latest : s.live)

// A service that was never deployed, which is a change itself
export const isNew = (s: Service) => s.changes.some((c) => c.what === 'service')

// One with no image yet has nothing to run, so it waits while the rest deploy
export const deployable = (services: Service[]) => stagedServices(services).filter((s) => s.settings.image !== '')

// How many changes there are to deploy, where one that nobody changed but has to deploy again counts as one
export const changeCount = (services: Service[]) => stagedServices(services).reduce((n, s) => n + Math.max(1, s.changes.length), 0)

// What a service has staged, in a word or two, or nothing
export function stagedLabel(s: Service) {
  if (!s.staged || s.deleting) return undefined
  if (isNew(s)) return 'New'
  return s.changes.length > 0 ? plural(s.changes.length, 'change', 'changes') : 'To deploy'
}

// The services whose volumes deploying stops for a moment: those that run on one already, and still will
export const stopsToDeploy = (services: Service[]) =>
  deployable(services).filter((s) => s.live?.settings.mounts?.length && s.settings.mounts?.length)

const none = 'None'

// Each setting by the name a change has it by: what it's called, and what it is, in words
const settings: Record<Exclude<StagedChange['what'], 'service' | 'login' | 'variable' | 'key' | 'volume' | 'node'>, [string, (s: ServiceSettings) => string]> = {
  image: ['Image', (s) => s.image || none],
  ports: ['Ports', (s) => s.ports.map((p) => (p.onNodes ? `${p.number} (on every node too)` : p.number)).join(', ') || none],
  health: ['Health check', (s) => s.health || none],
  cpu: ['CPU', (s) => formatCpu(s.cpu)],
  memory: ['Memory', (s) => formatMemory(s.memory)],
  replicas: ['Replicas', (s) => String(s.replicas)],
  start: ['Start command', (s) => s.start || none],
  preDeploy: ['Pre-deploy command', (s) => s.preDeploy || none],
}

const kinds: Record<StagedChange['kind'], string> = { added: 'Added', changed: 'Changed', removed: 'Removed' }

/**
 * A change in words: what changed, and from what to what. Variables and logins are secret, so of those it says only how they
 * did.
 */
export function describeChange(s: Service, c: StagedChange): { label: string; from?: string; to: string } {
  const deployed = deployedOf(s)?.settings
  switch (c.what) {
    case 'service':
      return { label: s.name, to: kinds.added }
    case 'login':
      return { label: 'Registry login', to: kinds[c.kind] }
    case 'variable':
      return { label: c.name ?? 'Variable', to: kinds[c.kind] }
    case 'key':
      return { label: 'Access key', to: 'New key' }
    case 'volume': {
      const at = (of?: ServiceSettings) => of?.mounts?.find((m) => m.volumeId === c.volumeId)?.path ?? 'Not mounted'
      return { label: c.name ?? 'Volume', from: at(deployed), to: at(s.settings) }
    }
    case 'node':
      return { label: 'Node', from: s.volumes.find((v) => v.nodeName)?.nodeName, to: c.name ?? kinds[c.kind] }
    default: {
      const [label, value] = settings[c.what]
      return { label, from: deployed && value(deployed), to: value(s.settings) }
    }
  }
}
