import type { Cluster, ClusterActivity, Cni, ContainerRuntime } from '@/api/api.gen'

export const runtimeLabels: Record<ContainerRuntime, string> = { containerd: 'containerd', 'cri-o': 'CRI-O' }

export const cniLabels: Record<Cni, string> = { flannel: 'Flannel', cilium: 'Cilium' }

export const plural = (count: number, one: string, many: string) => `${count} ${count === 1 ? one : many}`

// "1 control plane, 2 workers"; a cluster without workers shows only its control planes
export function nodeSummary(nodes: Cluster['nodes']) {
  const controlPlanes = nodes.filter((node) => node.role === 'control-plane').length
  const workers = nodes.length - controlPlanes
  const summary = plural(controlPlanes, 'control plane', 'control planes')
  return workers === 0 ? summary : `${summary}, ${plural(workers, 'worker', 'workers')}`
}

// "Kubernetes 1.37 · containerd · Flannel · 1 control plane, 2 workers"
export const clusterSummary = (cluster: Cluster) =>
  [
    `Kubernetes ${cluster.kubernetesVersion}`,
    runtimeLabels[cluster.containerRuntime],
    cniLabels[cluster.cni],
    nodeSummary(cluster.nodes),
  ].join(' · ')

// The first worker-N name no node uses yet, counting on from the workers there are
export function nextWorkerName(takenNames: Iterable<string>, workerCount: number) {
  const taken = new Set(takenNames)
  let n = workerCount + 1
  while (taken.has(`worker-${n}`)) n++
  return `worker-${n}`
}

// Velrod's latest run on a cluster in words, as "Checking worker-2" or "Upgraded from 1.37.3 to 1.37.4", naming the
// node it ran on alone
export function activityText(a: ClusterActivity, node?: string) {
  const busy = a.status === 'queued' || a.status === 'running'
  const failed = a.status === 'failed'
  switch (a.kind) {
    case 'checks': {
      const what = node ?? 'its nodes'
      if (a.checksFailed) return node ? `${node}'s checks failed` : "Its nodes' checks failed"
      return busy ? `Checking ${what}` : failed ? `Couldn't check ${what}` : `Checked ${what}`
    }
    case 'setup':
      if (node) return busy ? `Setting up ${node}` : failed ? `${node}'s setup failed` : `Set up ${node}`
      return busy ? 'Setting up' : failed ? 'Setup failed' : 'Set up'
    case 'upgrade':
      return busy ? `Upgrading to ${a.toRelease}` : failed ? `Upgrade to ${a.toRelease} failed` : `Upgraded from ${a.fromRelease} to ${a.toRelease}`
    case 'gateway':
      return busy ? 'Bringing public traffic in' : failed ? "Couldn't bring public traffic in" : 'Brought public traffic in'
    case 'gateway-off':
      return busy ? 'Turning public traffic off' : failed ? "Couldn't turn public traffic off" : 'Turned public traffic off'
    case 'certificates':
      return busy ? 'Renewing its certificates' : failed ? "Couldn't renew its certificates" : 'Renewed its certificates'
    case 'rollback': {
      // A rollback that deletes is how a node is removed, or the cluster deleted; once done, it's gone with them
      if (a.thenDelete && node) return busy ? `Removing ${node}` : `Couldn't remove ${node}`
      if (a.thenDelete) return busy ? 'Deleting' : "Couldn't delete it"
      const what = a.step === 'upgrade' ? 'the upgrade' : `${node ? `${node}'s` : 'its'} ${a.step === 'checks' ? 'checks' : 'setup'}`
      return busy ? `Rolling back ${what}` : failed ? `Couldn't roll back ${what}` : `Rolled back ${what}`
    }
  }
}
