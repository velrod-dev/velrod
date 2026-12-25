import type { ClusterSummary, Node, NodeFilesystem, NodeHealth, NodeStatus, NodeSummary } from '@/api/api.gen'
import { dayFormat, daysAway, formatShare, isPast, notReady } from '@/lib/format'

// The attention a state asks for: none, a look, action, a wait while Velrod works, or none yet as nothing's known
export type Tone = 'ok' | 'warning' | 'bad' | 'busy' | 'idle'

// What a state is about, which says where it's seen to: one of Velrod's runs, on the Operations page; what Velrod reads
// of the node or cluster; or, for a cluster, its nodes, each of which says why for itself
export type About = 'run' | 'reading' | 'nodes'

// How a node or cluster is, in a word or two, with what more there is to say
export type State = { tone: Tone; label: string; detail?: string; about: About }

const ofRun = (tone: Tone, label: string, detail?: string): State => ({ tone, label, detail, about: 'run' })
const ofReading = (tone: Tone, label: string, detail?: string): State => ({ tone, label, detail, about: 'reading' })

// Past this share, a node's memory or filesystem is nearly full: Kubernetes evicts Pods once a filesystem has less than
// 10% free, by default
export const nearlyFull = 0.9

export const conditionTitles: Record<string, string> = {
  MemoryPressure: 'Memory pressure',
  DiskPressure: 'Disk pressure',
  PIDPressure: 'Too many processes',
  NetworkUnavailable: 'Network unavailable',
}

const lifecycle: Record<NodeStatus, State> = {
  'not-checked': ofRun('idle', 'Not checked'),
  checking: ofRun('busy', 'Checking'),
  'checks-failed': ofRun('bad', 'Checks failed', 'Its page lists what failed, with the fixes Velrod can run.'),
  checked: ofRun('idle', 'Checked'),
  'setting-up': ofRun('busy', 'Setting up'),
  'set-up': ofRun('ok', 'Set up'),
  'setup-failed': ofRun('bad', 'Setup failed', 'Its page shows where setup stopped, to retry it or roll it back.'),
  upgrading: ofRun('busy', 'Upgrading'),
  'upgrade-failed': ofRun('bad', 'Upgrade failed', 'Its page shows where the upgrade stopped, to retry it or roll it back.'),
  'rolling-back': ofRun('busy', 'Rolling back'),
  'rollback-failed': ofRun('bad', 'Rollback failed', 'Its page shows where the rollback stopped, to run it again.'),
}

type Lifecycle = Pick<Node, 'status' | 'removing'>

// What a failed run says when it recorded no error, before what its log and table show
export const noError = 'It stopped without an error message.'

// Where Velrod is with a node: its checks, setup, upgrades and rollbacks, or its removal
export const lifecycleState = (node: Lifecycle): State => (node.removing ? ofRun('busy', 'Removing') : lifecycle[node.status])

// The local filesystem with the least room left, by share
export function fullest(filesystems: NodeFilesystem[] = []) {
  let most: NodeFilesystem | undefined
  for (const f of filesystems) if (f.size > 0 && (!most || f.used / f.size > most.used / most.size)) most = f
  return most
}

// The node's Ready condition, the one Kubernetes marks a node healthy by
const readyCondition = (k: NodeHealth['kubernetes']) => k?.conditions.find((c) => c.type === 'Ready')

// How a set-up node is, as Velrod last read it: whether it can, then whether Kubernetes counts it ready, then what
// else is wrong
function healthState(h: NodeHealth): State {
  if (h.problem) return ofReading('bad', "Can't read it", h.problem)
  if (!h.collected) return ofReading('idle', 'Not read', 'Velrod reads a node while its cluster is set up.')
  const k = h.kubernetes
  if (!k) return ofReading('idle', 'Not read yet')
  const ready = readyCondition(k)
  if (ready?.status !== 'True') {
    return ofReading('bad', 'Not ready', ready?.message ?? "Kubernetes doesn't count it ready, so no new Pods go to it.")
  }
  // Conditions that only show while something's wrong
  const pressure = k.conditions.find((c) => c.type !== 'Ready' && c.status === 'True')
  if (pressure) return ofReading('warning', conditionTitles[pressure.type] ?? pressure.type, pressure.message)
  const full = fullest(h.filesystems)
  if (full && full.used / full.size >= nearlyFull) {
    return ofReading('warning', 'Disk nearly full', `${full.path} is ${formatShare(full.used / full.size)} full.`)
  }
  if (k.unschedulable) return ofReading('warning', 'Cordoned', 'No new Pods go to it.')
  return ofReading('ok', 'Ready')
}

// A node's state: what Velrod is doing with it until it's set up, and how it is from then on
export const nodeState = (node: Lifecycle, health: NodeHealth): State =>
  node.removing || node.status !== 'set-up' ? lifecycleState(node) : healthState(health)

const runs = (nodes: Lifecycle[], status: NodeStatus) => nodes.some((n) => n.status === status)

// A cluster's state, from its summary and its nodes' statuses: until it's set up, how far its checks and setup are;
// then an upgrade, which runs across it, before how it is
export function clusterState(c: ClusterSummary, nodes: Lifecycle[]): State {
  if (c.deleting) return ofRun('busy', 'Deleting')
  if (!c.setUp) {
    const states = nodes.map(lifecycleState)
    return states.find((s) => s.tone === 'busy') ?? states.find((s) => s.tone === 'bad') ?? ofRun('idle', 'Not set up')
  }
  if (runs(nodes, 'upgrading')) return lifecycle.upgrading
  if (runs(nodes, 'upgrade-failed')) return lifecycle['upgrade-failed']
  if (c.problem) return ofReading('bad', "Can't read it", c.problem)
  if (!c.readAt) return ofReading('idle', 'Not read yet')
  if (c.controlPlaneReady === false) return ofReading('bad', 'Control plane not ready')
  if (c.nodesReady !== undefined && c.nodesReady < c.nodes) {
    return { tone: 'bad', label: 'Nodes not ready', detail: `${notReady(c.nodes - c.nodesReady, c.nodes, 'nodes')}.`, about: 'nodes' }
  }
  const workloads = c.workloads ?? 0
  if ((c.workloadsReady ?? 0) < workloads) {
    return ofReading('warning', 'Workloads not ready', `${notReady(workloads - (c.workloadsReady ?? 0), workloads, 'workloads')}.`)
  }
  return ofReading('ok', 'Ready')
}

const day = 86_400_000

/**
 * How a control plane's certificates are, going by when the first expires: fine until a month before, then worth
 * renewing, and pressing in its last week, since nothing reaches the API server once it's past.
 */
export function expiryTone(expiresAt: string): Tone {
  const left = Date.parse(expiresAt) - Date.now()
  return left > 30 * day ? 'ok' : left > 7 * day ? 'warning' : 'bad'
}

// What a cluster's certificates ask of a person, or nothing while they're fine
function certificatesState({ setUp, deleting, certificatesExpireAt: at }: ClusterSummary): State | undefined {
  const tone = setUp && !deleting && at ? expiryTone(at) : 'ok'
  if (!at || tone === 'ok') return undefined
  const on = dayFormat.format(new Date(at))
  return isPast(at)
    ? ofRun(tone, 'Certificates expired', `Since ${on}, nothing has reached its API server. Its Operations page says how to renew them.`)
    : ofRun(tone, `Certificates expire ${daysAway(at)}`, `Nothing reaches its API server after ${on} unless they're renewed. Its Operations page says how.`)
}

// A cluster as the Overview has it: its summary, its nodes, and its state
export type ClusterView = { summary: ClusterSummary; nodes: NodeSummary[]; state: State }

export function clusterViews(clusters: ClusterSummary[], nodes: NodeSummary[]): ClusterView[] {
  return clusters.map((summary) => {
    const own = nodes.filter((n) => n.node.clusterId === summary.id)
    return { summary, nodes: own, state: clusterState(summary, own.map((n) => n.node)) }
  })
}

// What needs attention: a cluster, one of its nodes, or a service of a project on it
export type Concern = {
  state: State
  cluster: ClusterSummary
  node?: Node
  service?: { id: string; name: string; projectId: string; projectName: string }
}

// Concerns, worst first, keeping each tone's in the order given
export const worstFirst = (list: Concern[]) =>
  list.filter((c) => c.state.tone === 'bad').concat(list.filter((c) => c.state.tone === 'warning'))

const asks = (s: State) => s.tone === 'bad' || s.tone === 'warning'

// What needs attention, worst first. A cluster says what's its own: whether Velrod can read it, its control plane,
// workloads, setup and upgrades. Its nodes, once it's set up, say why they aren't ready, so the cluster says so only
// when they don't account for all of its not-ready Nodes, as of one Velrod doesn't know. Its certificates ask for
// themselves, beside whatever else is wrong, which once they've expired is that Velrod can't read it.
export function concerns(views: ClusterView[]): Concern[] {
  const list: Concern[] = []
  for (const { summary, nodes, state } of views) {
    const own = summary.setUp && !summary.deleting ? nodes.flatMap(nodeConcern(summary)) : []
    const ownNotReady =
      summary.setUp && !summary.deleting
        ? nodes.filter(
            (n) =>
              asks(nodeState(n.node, n.health)) &&
              n.health.kubernetes !== undefined &&
              readyCondition(n.health.kubernetes)?.status !== 'True',
          ).length
        : 0
    const notReady = summary.nodes - (summary.nodesReady ?? 0)
    const certificates = certificatesState(summary)
    if (certificates) list.push({ state: certificates, cluster: summary })
    if (asks(state) && !(state.about === 'nodes' && ownNotReady >= notReady)) list.push({ state, cluster: summary })
    list.push(...own)
  }
  return worstFirst(list)
}

// A node's concern, unless it's a failed upgrade, which its cluster's speaks for
const nodeConcern =
  (cluster: ClusterSummary) =>
  ({ node, health }: NodeSummary): Concern[] => {
    const state = nodeState(node, health)
    return asks(state) && node.status !== 'upgrade-failed' ? [{ state, cluster, node }] : []
  }
