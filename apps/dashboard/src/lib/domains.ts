import type { Domain, DomainCertificate, DomainDns, DomainStatus, Gateway } from '@/api/api.gen'
import { isPrivateAddress } from '@/lib/addresses'
import type { State, Tone } from '@/lib/states'

const states: Record<DomainStatus, [Tone, string]> = {
  off: ['idle', 'Off'],
  no_dns: ['warning', 'Needs a DNS record'],
  pending: ['busy', 'On its way'],
  problem: ['bad', 'Not working'],
  ready: ['ok', 'Ready'],
}

// A domain's state, whose detail says what it means and what to do
export function domainState(d: Domain): State {
  const [tone, label] = states[d.status]
  return { tone, label, detail: d.message, about: 'reading' }
}

const leads: Record<DomainDns['leads'], [Tone, string]> = {
  here: ['ok', 'Its DNS leads here'],
  nowhere: ['warning', 'Needs a DNS record'],
  elsewhere: ['bad', 'Its DNS leads elsewhere'],
  unsure: ['warning', "Can't tell where its DNS leads"],
}

// Where a base domain's DNS leads, as a state, busy until Velrod has looked
export function dnsState(dns?: DomainDns): State {
  const [tone, label] = dns ? leads[dns.leads] : (['busy', 'Looking its DNS up'] as const)
  return { tone, label, detail: dns?.message, about: 'reading' }
}

// Whether its DNS still has to be made to lead here, so the records it needs show
export const needsRecords = (d: Domain) => d.status !== 'off' && (d.dns?.leads === 'nowhere' || d.dns?.leads === 'elsewhere')

// Whether Velrod is at work on it, and not waiting for someone to change its DNS
export const domainBusy = (d: Domain) => d.status !== 'off' && (lookingUp(d.dns) || (d.status === 'pending' && d.dns?.leads === 'here'))

// Whether Velrod is about to look a name's DNS up, for the first time or again
export const lookingUp = (dns?: DomainDns) => dns?.checkedAt === undefined

export const domainUrl = (d: Domain) => `https://${d.hostname}`

export const issuerNames: Record<DomainCertificate, string> = { public: "Let's Encrypt", private: "the cluster's own authority" }

// The certificate a new name most likely wants: Let's Encrypt reaches no cluster whose addresses are all private, unless a
// router leads to it
export function likelyCertificate(gateway: Gateway): DomainCertificate {
  const addresses = gateway.nodes.flatMap((n) => n.addresses)
  return addresses.length > 0 && addresses.every(isPrivateAddress) ? 'private' : 'public'
}
