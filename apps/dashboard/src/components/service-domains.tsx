import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { ExternalLinkIcon } from 'lucide-react'
import { useRef, useState, type ReactNode } from 'react'
import { useCheckDomain, type Domain, type Gateway, type Project, type Service } from '@/api/api.gen'
import { Announcement } from '@/components/announcement'
import { Authority } from '@/components/certificates'
import type { ConfirmDialogHandle } from '@/components/confirm-dialog'
import { CopyButton } from '@/components/copy-button'
import { DnsRecords } from '@/components/dns-records'
import { AddDomain, ChangePort, RemoveDomain } from '@/components/domain-dialogs'
import { Notice } from '@/components/notice'
import { RowMenu } from '@/components/row-menu'
import { StateBadge } from '@/components/state-badge'
import { Button } from '@/components/ui/button'
import { useAllowed } from '@/hooks/use-allowed'
import { useRefreshServices } from '@/hooks/use-refresh-services'
import { dnsTrouble, domainState, domainUrl, issuerNames, lookingUp } from '@/lib/domains'
import { dayFormat } from '@/lib/format'
import { gatewayQuery, isPrivateAddress } from '@/lib/gateway'
import { textLink } from '@/lib/styles'

/** The names visitors reach the service at: how each does, the DNS records one needs, and adding, changing or removing them. */
export function ServiceDomains({ project, service }: { project: Project; service: Service }) {
  const { clusterId, clusterName } = project.environment
  const gateway = useQuery(gatewayQuery(clusterId))
  const canDeploy = useAllowed('deploy') && !service.deleting
  const refresh = useRefreshServices(project.id)
  const [notice, setNotice] = useState('')
  const headingRef = useRef<HTMLHeadingElement>(null)
  const { domains } = service
  const changes = useChanges(domains)

  const changed = (message: string) => {
    setNotice(message)
    refresh(service.id)
    void gateway.refetch()
  }

  return (
    <section aria-labelledby="domains-heading" className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 id="domains-heading" ref={headingRef} tabIndex={-1} className="text-sm font-medium outline-none">
          Domains
        </h3>
        {gateway.data && takesTraffic(gateway.data) && canDeploy && service.settings.ports.length > 0 ? (
          <AddDomain service={service} gateway={gateway.data} onAdded={(d) => changed(`Added ${d.hostname}.`)} />
        ) : null}
      </div>
      <Notice message={notice} />
      <Announcement message={changes} />
      {domains.length > 0 ? (
        <ul className="flex flex-col rounded-lg border">
          {domains.map((d) => (
            <DomainRow
              key={d.id}
              domain={d}
              service={service}
              canChange={canDeploy}
              onChanged={changed}
              // Its row goes, and its menu with it
              onRemoved={() => {
                changed(`Removed ${d.hostname}.`)
                headingRef.current?.focus()
              }}
            />
          ))}
        </ul>
      ) : null}
      <Hint project={project} service={service} gateway={gateway.data} failed={gateway.isError} canAdd={canDeploy} />
      {domains.some((d) => d.certificate === 'private') && gateway.data?.authority ? (
        <Authority clusterName={clusterName} certificate={gateway.data.authority} />
      ) : null}
    </section>
  )
}

// The domains that are another way than they last were, for a screen reader, which reads a message whole
function useChanges(domains: Domain[]) {
  const [last, setLast] = useState({ domains, message: '' })
  if (last.domains !== domains) {
    const was = new Map(last.domains.map((d) => [d.id, d.status]))
    const changed = domains.filter((d) => was.has(d.id) && was.get(d.id) !== d.status)
    setLast({ domains, message: changed.map((d) => `${d.hostname}: ${domainState(d).label}.`).join(' ') || last.message })
  }
  return last.message
}

const takesTraffic = (gateway: Gateway) => gateway.installed && gateway.nodes.length > 0

// What to do for visitors to reach the service, while there's something
function Hint({
  project,
  service,
  gateway,
  failed,
  canAdd,
}: {
  project: Project
  service: Service
  gateway?: Gateway
  failed: boolean
  canAdd: boolean
}) {
  const { clusterId, clusterName } = project.environment
  const count = service.domains.length
  let text: ReactNode
  if (!gateway) {
    if (!failed) return null
    text = "Velrod couldn't load how public traffic comes in. Reload the page to try again."
  } else if (!takesTraffic(gateway)) {
    text = (
      <>
        {count === 0 ? 'Visitors can reach it at a domain' : count === 1 ? 'It works again' : 'They work again'} once {clusterName} takes public traffic.
        That's turned on in{' '}
        <Link to="/clusters/$clusterId/operations" params={{ clusterId }} className={textLink(true)}>
          {clusterName}'s operations
        </Link>
        .
      </>
    )
  } else if (count > 0) {
    return null
  } else if (service.settings.ports.length > 0) {
    const why = service.bucket ? 'for signed links to its files. They stay private otherwise.' : 'for visitors to reach it over HTTPS.'
    text = `None: only the project reaches it.${canAdd ? ` Add a domain ${why}` : ''}`
  } else {
    text = 'None. It listens on no port, so there is nothing for visitors to reach.'
  }
  return <p className="text-sm text-pretty text-muted-foreground">{text}</p>
}

// One domain: its link, how it is, the records it needs, and what can be done with it
function DomainRow({
  domain: d,
  service,
  canChange,
  onChanged,
  onRemoved,
}: {
  domain: Domain
  service: Service
  canChange: boolean
  onChanged: (message: string) => void
  onRemoved: () => void
}) {
  const portRef = useRef<ConfirmDialogHandle>(null)
  const removeRef = useRef<ConfirmDialogHandle>(null)
  const state = domainState(d)
  const trouble = dnsTrouble(d)
  const { ports } = service.settings
  const port = d.port ?? ports[0]?.number
  // Another to pick, as when it leads to one its service had before
  const canMove = ports.some((p) => p.number !== port)
  return (
    <li className="flex flex-col gap-2 border-b px-3 py-3 text-sm last:border-b-0">
      <div className="flex items-start gap-2">
        <div className="flex min-w-0 flex-1 flex-col gap-1">
          <span className="flex min-w-0 items-center gap-1">
            {d.status === 'ready' ? (
              <a href={domainUrl(d)} target="_blank" rel="noreferrer" className={`${textLink()} min-w-0 font-medium wrap-anywhere`}>
                {d.hostname}
                <ExternalLinkIcon aria-hidden="true" className="ms-1 inline size-3.5 align-[-0.125em] text-muted-foreground" />
                <span className="sr-only"> (opens in a new tab)</span>
              </a>
            ) : (
              <span className="min-w-0 font-medium wrap-anywhere">{d.hostname}</span>
            )}
            <CopyButton text={domainUrl(d)} label={`Copy ${domainUrl(d)}`} />
          </span>
          <StateBadge state={state} />
        </div>
        {canChange ? (
          <RowMenu
            name={d.hostname}
            items={[
              ...(canMove ? [{ label: 'Change port…', dialogRef: portRef }] : []),
              { label: 'Remove…', dialogRef: removeRef, destructive: true },
            ]}
          />
        ) : null}
      </div>
      <p className="text-pretty wrap-anywhere text-muted-foreground">
        {d.status === 'ready'
          ? `Leads to port ${port}, with a certificate from ${issuerNames[d.certificate]}${d.expiresAt ? `, renewed before ${dayFormat.format(new Date(d.expiresAt))}` : ''}.`
          : state.detail}
      </p>
      {/* When Velrod can't tell, its DNS may be right all the same, so it isn't said to need anything */}
      {trouble?.leads === 'unsure' ? <p className="text-pretty wrap-anywhere text-muted-foreground">{trouble.message}</p> : null}
      {trouble && trouble.leads !== 'unsure' ? <NeededRecords domain={d} /> : null}
      {trouble && canChange ? <CheckDns domain={d} onChecked={onChanged} /> : null}
      {canMove ? <ChangePort ref={portRef} domain={d} service={service} onChanged={() => onChanged(`Changed where ${d.hostname} leads.`)} /> : null}
      <RemoveDomain ref={removeRef} domain={d} service={service} onRemoved={onRemoved} />
    </li>
  )
}

// The records its DNS needs, and what to use instead when only its own network reaches them
function NeededRecords({ domain: d }: { domain: Domain }) {
  const several = d.records.length > 1
  return (
    <div className="flex flex-col gap-2">
      <p className="text-pretty">{several ? 'Its DNS needs these records, one for each node:' : 'Its DNS needs this record:'}</p>
      <DnsRecords of={d.hostname} records={d.records} />
      {d.certificate === 'public' && d.records.every((r) => isPrivateAddress(r.value)) ? (
        <p className="text-pretty text-muted-foreground">
          Only your own network reaches {several ? 'those addresses' : 'that address'}, and Let's Encrypt can't. If a router sends ports 80 and 443 on to the
          cluster, use the router's public address in the record.
        </p>
      ) : null}
    </div>
  )
}

function CheckDns({ domain: d, onChecked }: { domain: Domain; onChecked: (message: string) => void }) {
  const check = useCheckDomain()
  // Until Velrod has looked, which its row wouldn't show otherwise when nothing's changed
  const busy = check.isPending || lookingUp(d.dns)
  return (
    <Button
      size="sm"
      variant="outline"
      className="self-start aria-disabled:opacity-50"
      aria-disabled={busy}
      onClick={() => {
        if (busy) return
        check.mutate(
          { domainId: d.id },
          {
            onSuccess: () => onChecked(`Looking up ${d.hostname} again.`),
            onError: (err: Error) => onChecked(`Couldn't look ${d.hostname} up. ${err.message}`),
          },
        )
      }}
    >
      {busy ? 'Checking DNS…' : 'Check DNS now'}
      {/* Several can need it, each with a button of its own */}
      <span className="sr-only">for {d.hostname}</span>
    </Button>
  )
}
