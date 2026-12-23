import type { Domain, DomainCertificate, DomainDns, DomainStatus } from '@/api/api.gen'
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

// What keeps its DNS from leading here, as far as that keeps the domain from working: a record it needs, one that leads
// elsewhere, or Velrod not being able to tell
export const dnsTrouble = (d: Domain) => (d.status === 'off' || d.status === 'ready' || d.dns?.leads === 'here' ? undefined : d.dns)

// Whether Velrod is at work on it, and not waiting for someone to change its DNS
export const domainBusy = (d: Domain) => d.status !== 'off' && (lookingUp(d.dns) || (d.status === 'pending' && d.dns?.leads === 'here'))

// Whether Velrod is about to look a name's DNS up, for the first time or again
export const lookingUp = (dns?: DomainDns) => dns?.checkedAt === undefined

export const domainUrl = (d: Domain) => `https://${d.hostname}`

export const issuerNames: Record<DomainCertificate, string> = { public: "Let's Encrypt", private: "the cluster's own authority" }
