import type { Cluster, Cni, ContainerRuntime } from '@/api/api.gen'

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
