import { queryOptions } from '@tanstack/react-query'
import {
  discoverCluster,
  type ConnectCluster,
  type ControlPlaneLogin,
  type DiscoveredCluster,
  type FieldError,
} from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'

/**
 * A cluster as its control plane describes it, read over the login given. Reading changes nothing, so it's a query,
 * and a reload part way through the connect form reads the cluster again rather than lose it.
 */
export const discoveredClusterQuery = (login: ControlPlaneLogin) =>
  queryOptions({
    queryKey: ['discovered-cluster', login] as const,
    queryFn: async ({ signal }) => successData(await discoverCluster(login, { signal })),
    // Each read logs in over SSH and can take up to a minute, so it runs only when asked for
    staleTime: Infinity,
    retry: false,
    refetchOnWindowFocus: false,
  })

/**
 * The connect form names each Node's login as the connect request does: nodes[i], in the order the cluster's Nodes
 * were read, which puts the control plane first.
 */
export const loginPrefix = (index: number) => `nodes[${index}].`

// The control plane's login, read with discover, which names its fields without the prefix
export function toLogin(values: Map<string, string>): ControlPlaneLogin {
  const text = (name: string) => values.get(loginPrefix(0) + name) ?? ''
  return { address: text('address'), sshPort: Number(text('sshPort')), sshUser: text('sshUser') }
}

// Discover's field errors, named as the form names the control plane's fields
export function asControlPlaneErrors(err: Error): Error {
  if (!(err instanceof ApiError) || !err.problem?.errors) return err
  const errors = err.problem.errors.map((e: FieldError) => ({ ...e, field: loginPrefix(0) + e.field }))
  return new ApiError(err.status, { ...err.problem, errors }, err.message)
}

// The request the form's values make, with a login for each Node the cluster was read with
export function toConnectCluster(values: Map<string, string>, cluster: DiscoveredCluster): ConnectCluster {
  const text = (name: string) => values.get(name) ?? ''
  return {
    name: text('name'),
    nodes: cluster.nodes.map((node, i) => ({
      role: node.role,
      name: node.name,
      address: text(`${loginPrefix(i)}address`),
      sshPort: Number(text(`${loginPrefix(i)}sshPort`)),
      sshUser: text(`${loginPrefix(i)}sshUser`),
    })),
  }
}

// Why the login of each node that failed did, by its index, from a connect the server refused
export function nodeProblems(err: Error): Map<number, string> {
  const problems = new Map<number, string>()
  if (!(err instanceof ApiError) || err.status !== 422) return problems
  for (const { field, message } of err.problem?.errors ?? []) {
    const index = /^nodes\[(\d+)\]$/.exec(field)?.[1]
    if (index !== undefined) problems.set(Number(index), message)
  }
  return problems
}
