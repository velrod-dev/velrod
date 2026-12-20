import type { ClusterSummary, Node, NodeFilesystem, NodeHealth, NodeStatus, NodeSummary } from '@/api/api.gen'
import { formatShare, notReady } from '@/lib/format'

// The attention a state asks for: none, a look, action, a wait while Velrod works, or none yet as nothing's known
export type Tone = 'ok' | 'warning' | 'bad' | 'busy' | 'idle'

// How a node or cluster is, in a word or two, with what more there is to say
export type State = { tone: Tone; label: string; detail?: string }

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
  'not-checked': { tone: 'idle', label: 'Not checked' },
  checking: { tone: 'busy', label: 'Checking' },
  'checks-failed': { tone: 'bad', label: 'Checks failed', detail: 'Its page lists what failed, with the fixes Velrod can run.' },
  checked: { tone: 'idle', label: 'Checked' },
  'setting-up': { tone: 'busy', label: 'Setting up' },
  'set-up': { tone: 'ok', label: 'Set up' },
  'setup-failed': { tone: 'bad', label: 'Setup failed', detail: 'Its page shows where setup stopped, to retry it or roll it back.' },
  upgrading: { tone: 'busy', label: 'Upgrading' },
  'upgrade-failed': { tone: 'bad', label: 'Upgrade failed', detail: 'Its page shows where the upgrade stopped, to retry it or roll it back.' },
  'rolling-back': { tone: 'busy', label: 'Rolling back' },
  'rollback-failed': { tone: 'bad', label: 'Rollback failed', detail: 'Its page shows where the rollback stopped, to run it again.' },
}

type Lifecycle = Pick<Node, 'status' | 'removing'>

// What a failed run says when it recorded no error, before what its log and table show
export const noError = 'It stopped without an error message.'

// Where Velrod is with a node: its checks, setup, upgrades and rollbacks, or its removal
export const lifecycleState = (node: Lifecycle): State => (node.removing ? { tone: 'busy', label: 'Removing' } : lifecycle[node.status])

// The local filesystem with the least room left, by share
export function fullest(filesystems: NodeFilesystem[] = []) {
  let most: NodeFilesystem | undefined
  for (const f of filesystems) if (f.size > 0 && (!most || f.used / f.size > most.used / most.size)) most = f
  return most
}

// How a set-up node is, as Velrod last read it: whether it can, then whether Kubernetes counts it ready, then what
// else is wrong
function healthState(h: NodeHealth): State {
  if (h.problem) return { tone: 'bad', label: "Can't read it", detail: h.problem }
  if (!h.collected) return { tone: 'idle', label: 'Not read', detail: 'Velrod reads a node while its cluster is set up.' }
  const k = h.kubernetes
  if (!k) return { tone: 'idle', label: 'Not read yet' }
  const ready = k.conditions.find((c) => c.type === 'Ready')
  if (ready?.status !== 'True') {
    return { tone: 'bad', label: 'Not ready', detail: ready?.message ?? "Kubernetes doesn't count it ready, so no new Pods go to it." }
  }
  // Conditions that only show while something's wrong
  const pressure = k.conditions.find((c) => c.type !== 'Ready' && c.status === 'True')
  if (pressure) return { tone: 'warning', label: conditionTitles[pressure.type] ?? pressure.type, detail: pressure.message }
  const full = fullest(h.filesystems)
  if (full && full.used / full.size >= nearlyFull) {
    return { tone: 'warning', label: 'Disk nearly full', detail: `${full.path} is ${formatShare(full.used / full.size)} full.` }
  }
  if (k.unschedulable) return { tone: 'warning', label: 'Cordoned', detail: 'No new Pods go to it.' }
  return { tone: 'ok', label: 'Ready' }
}

// A node's state: what Velrod is doing with it until it's set up, and how it is from then on
export const nodeState = (node: Lifecycle, health: NodeHealth): State =>
  node.removing || node.status !== 'set-up' ? lifecycleState(node) : healthState(health)

const runs = (nodes: Lifecycle[], status: NodeStatus) => nodes.some((n) => n.status === status)

// A cluster's state, from its summary and its nodes' statuses: until it's set up, how far its checks and setup are;
// then an upgrade, which runs across it, before how it is
export function clusterState(c: ClusterSummary, nodes: Lifecycle[]): State {
  if (c.deleting) return { tone: 'busy', label: 'Deleting' }
  if (!c.setUp) {
    const states = nodes.map(lifecycleState)
    return states.find((s) => s.tone === 'busy') ?? states.find((s) => s.tone === 'bad') ?? { tone: 'idle', label: 'Not set up' }
  }
  if (runs(nodes, 'upgrading')) return lifecycle.upgrading
  if (runs(nodes, 'upgrade-failed')) return lifecycle['upgrade-failed']
  if (c.problem) return { tone: 'bad', label: "Can't read it", detail: c.problem }
  if (!c.readAt) return { tone: 'idle', label: 'Not read yet' }
  if (c.controlPlaneReady === false) return { tone: 'bad', label: 'Control plane not ready' }
  if (c.nodesReady !== undefined && c.nodesReady < c.nodes) {
    return { tone: 'bad', label: 'Nodes not ready', detail: `${notReady(c.nodes - c.nodesReady, c.nodes, 'nodes')}.` }
  }
  const workloads = c.workloads ?? 0
  if ((c.workloadsReady ?? 0) < workloads) {
    return { tone: 'warning', label: 'Workloads not ready', detail: `${notReady(workloads - (c.workloadsReady ?? 0), workloads, 'workloads')}.` }
  }
  return { tone: 'ok', label: 'Ready' }
}

// A cluster as the Overview has it: its summary, its nodes, and its state
export type ClusterView = { summary: ClusterSummary; nodes: NodeSummary[]; state: State }

export function clusterViews(clusters: ClusterSummary[], nodes: NodeSummary[]): ClusterView[] {
  return clusters.map((summary) => {
    const own = nodes.filter((n) => n.node.clusterId === summary.id)
    return { summary, nodes: own, state: clusterState(summary, own.map((n) => n.node)) }
  })
}

// Something that needs a person: a cluster's or node's state that is bad or a warning. One of Velrod's runs that
// failed is seen to on the Operations page.
export type Concern = { state: State; cluster: ClusterSummary; node?: Node; operations: boolean }

const asks = (s: State) => s.tone === 'bad' || s.tone === 'warning'

// What needs attention, worst first. A cluster says what's its own: whether Velrod can read it, its control plane,
// workloads, setup and upgrades. Its nodes, once it's set up, say why they aren't ready, so the cluster says so only
// when none does, as of a Node Velrod doesn't know.
export function concerns(views: ClusterView[]): Concern[] {
  const list: Concern[] = []
  for (const { summary, nodes, state } of views) {
    const own = summary.setUp && !summary.deleting ? nodes.flatMap(nodeConcern(summary)) : []
    if (asks(state) && !(state.label === 'Nodes not ready' && own.length > 0)) {
      list.push({ state, cluster: summary, operations: !summary.setUp || state.label === lifecycle['upgrade-failed'].label })
    }
    list.push(...own)
  }
  return list.filter((c) => c.state.tone === 'bad').concat(list.filter((c) => c.state.tone === 'warning'))
}

// A node's concern, unless it's a failed upgrade, which its cluster's speaks for
const nodeConcern =
  (cluster: ClusterSummary) =>
  ({ node, health }: NodeSummary): Concern[] => {
    const state = nodeState(node, health)
    return asks(state) && node.status !== 'upgrade-failed' ? [{ state, cluster, node, operations: node.status !== 'set-up' }] : []
  }
