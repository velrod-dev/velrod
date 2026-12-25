import { queryOptions } from '@tanstack/react-query'
import { getCertificates, type ClusterCertificate, type ClusterCertificates } from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { startOfDay } from '@/lib/format'
import { readInterval } from '@/lib/metrics'
import { runPoll } from '@/lib/setups'

// When the certificates of the cluster's control plane expire, asked again while a run renews them, until Velrod has
// first read them, and once a minute after, as an upgrade renews them too
export const certificatesQuery = (clusterId: string) =>
  queryOptions({
    queryKey: ['certificates', clusterId] as const,
    refetchInterval: (query: { state: { data?: ClusterCertificates } }) => {
      const { run, readAt } = query.state.data ?? {}
      if (run?.status === 'queued' || run?.status === 'running') return runPoll
      return readAt ? 60_000 : readInterval
    },
    queryFn: async ({ signal }): Promise<ClusterCertificates> => successData(await getCertificates(clusterId, { signal })),
  })

// Who can renew a certificate: Velrod, with kubeadm; whoever keeps the key that signs it, when that's elsewhere; or for an
// authority, whoever replaces it by hand
export type Renewer = 'velrod' | 'elsewhere' | 'by-hand'

export type CertificateGroup = { renewer: Renewer; names: string[]; expiresAt: string }

/** The certificates that expire on the same day and are renewed the same way, together, the first to expire first. */
export function certificateGroups({ certificates, authorities }: ClusterCertificates): CertificateGroup[] {
  const groups = new Map<string, CertificateGroup>()
  const add = (renewer: Renewer, c: ClusterCertificate) => {
    const key = `${startOfDay(c.expiresAt)}/${renewer}`
    const group = groups.get(key)
    if (!group) groups.set(key, { renewer, names: [c.name], expiresAt: c.expiresAt })
    else {
      group.names.push(c.name)
      if (Date.parse(c.expiresAt) < Date.parse(group.expiresAt)) group.expiresAt = c.expiresAt
    }
  }
  for (const c of certificates) add(c.external ? 'elsewhere' : 'velrod', c)
  for (const a of authorities) add('by-hand', a)
  return [...groups.values()].sort((a, b) => Date.parse(a.expiresAt) - Date.parse(b.expiresAt))
}
