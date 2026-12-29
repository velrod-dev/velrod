import type { ServiceSettings } from '@/api/api.gen'

// A service's settings as its form holds them, as typed, before they're numbers
export type SettingsDraft = {
  image: string
  ports: { key: number; number: string; onNodes: boolean }[]
  health: string
  cpu: string
  memory: string
  replicas: string
  start: string
  preDeploy: string
}

// The sections a service's settings are in, the same while it's added as once it's there
export const settingsSections = {
  general: { id: 'settings-general', title: 'General' },
  source: { id: 'settings-source', title: 'Source' },
  network: { id: 'settings-network', title: 'Networking' },
  resources: { id: 'settings-resources', title: 'Resources' },
  commands: { id: 'settings-commands', title: 'Commands' },
}

// Of a service that volumes tie to a node, which isn't one of its draft's settings
export const nodeSection = { id: 'settings-node', title: 'Node' }

let nextKey = 0
export const portRow = (number = '', onNodes = false) => ({ key: nextKey++, number, onNodes })

export const draftOf = (s: ServiceSettings): SettingsDraft => ({
  image: s.image,
  ports: s.ports.map((p) => portRow(String(p.number), p.onNodes)),
  health: s.health,
  cpu: String(s.cpu),
  memory: String(s.memory),
  replicas: String(s.replicas),
  start: s.start ?? '',
  preDeploy: s.preDeploy ?? '',
})

// What a new service starts with, as the server gives one it's not told otherwise
export const newDraft = (): SettingsDraft => ({ image: '', ports: [], health: '', cpu: '250', memory: '512', replicas: '1', start: '', preDeploy: '' })

export const settingsOf = (d: SettingsDraft): ServiceSettings => ({
  image: d.image.trim(),
  ports: d.ports.map((p) => ({ number: Number(p.number), onNodes: p.onNodes })),
  health: d.health.trim(),
  cpu: Number(d.cpu),
  memory: Number(d.memory),
  replicas: Number(d.replicas),
  start: d.start.trim() || undefined,
  preDeploy: d.preDeploy.trim() || undefined,
})

// What each field's server message continues, as in "Memory must be between 16 and 262144 MiB"
export const settingsLabels: Record<string, string> = {
  name: 'Name',
  'settings.image': 'Image',
  'settings.health': 'Health check',
  'settings.cpu': 'CPU',
  'settings.memory': 'Memory',
  'settings.replicas': 'Replicas',
  'settings.start': 'Start command',
  'settings.preDeploy': 'Pre-deploy command',
  'login.username': 'Username',
  'login.password': 'Token',
}

// A port row's field names, as the API names them
export const portLabels = (count: number) =>
  Object.fromEntries(Array.from({ length: count }, (_, i) => [`settings.ports[${i}].number`, `Port ${i + 1}`]))

// The fields whose server errors a change to the ports may fix: each port's, and the health check's, which needs one
export const portFields = (count: number) => [...Object.keys(portLabels(count)), 'settings.health']
