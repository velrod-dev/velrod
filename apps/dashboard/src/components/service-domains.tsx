import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { ExternalLinkIcon } from 'lucide-react'
import { useRef, useState } from 'react'
import { useCheckDomain, type Domain, type Project, type Service } from '@/api/api.gen'
import { Announcement } from '@/components/announcement'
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
import { domainState, domainUrl, issuerNames, needsRecords } from '@/lib/domains'
import { dayFormat } from '@/lib/format'
import { isPrivateAddress } from '@/lib/addresses'
import { gatewayQuery } from '@/lib/gateway'
import { downloadText } from '@/lib/logs'
import { textLink } from '@/lib/styles'

/** The names visitors reach the service at: how each does, the DNS records one needs, and adding, changing or removing them. */
export function ServiceDomains({ project, service }: { project: Project; service: Service }) {
  const { clusterId, clusterName } = project.environment
  const gateway = useQuery(gatewayQuery(clusterId))
  const canDeploy = useAllowed('deploy') && !service.deleting
  const refresh = useRefreshServices(project.id)
  const [notice, setNotice] = useState('')
  const headingRef = useRef<HTMLHeadingElement>(null)
  const on = gateway.data?.installed === true && gateway.data.nodes.length > 0
  const { domains } = service
  // What changed since the panel opened, for a screen reader, not how each was then
  const now = domains.map((d) => `${d.hostname}: ${domainState(d).label}.`).join(' ')
  const [first] = useState(now)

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
        {gateway.data && on && canDeploy && service.settings.ports.length > 0 ? (
          <AddDomain service={service} gateway={gateway.data} onAdded={(d) => changed(`Added ${d.hostname}.`)} />
        ) : null}
      </div>
      <Notice message={notice} />
      <Announcement message={now === first ? '' : now} />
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
      {!gateway.data ? (
        gateway.isError ? (
          <p className="text-sm text-muted-foreground">Velrod couldn't load how public traffic comes in. Reload the page to try again.</p>
        ) : null
      ) : !on ? (
        <p className="text-sm text-pretty text-muted-foreground">
          {domains.length > 0 ? 'They work again once' : 'Visitors can reach it at a domain once'} {clusterName} takes public traffic, which its{' '}
          <Link to="/clusters/$clusterId/operations" params={{ clusterId }} className={textLink(true)}>
            operations
          </Link>{' '}
          turn on.
        </p>
      ) : domains.length === 0 ? (
        <p className="text-sm text-pretty text-muted-foreground">
          {service.settings.ports.length > 0
            ? 'None: only the project reaches it. Add a domain for visitors to reach it over HTTPS.'
            : 'None. It listens on no port, so there is nothing for visitors to reach.'}
        </p>
      ) : null}
      {domains.some((d) => d.certificate === 'private') && gateway.data?.authority ? (
        <Authority clusterName={clusterName} certificate={gateway.data.authority} />
      ) : null}
    </section>
  )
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
  const check = useCheckDomain()
  const portRef = useRef<ConfirmDialogHandle>(null)
  const removeRef = useRef<ConfirmDialogHandle>(null)
  const state = domainState(d)
  const records = needsRecords(d)
  const hidden = d.certificate === 'public' && d.records.every((r) => isPrivateAddress(r.value))
  const port = d.port ?? service.settings.ports[0]?.number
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
              ...(service.settings.ports.length > 1 ? [{ label: 'Change port…', dialogRef: portRef }] : []),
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
      {/* Its DNS may be right all the same, so it isn't said to need anything */}
      {d.dns?.leads === 'unsure' && d.dns.message && d.status !== 'ready' ? (
        <p className="text-pretty wrap-anywhere text-muted-foreground">{d.dns.message}</p>
      ) : null}
      {records ? (
        <div className="flex flex-col gap-2">
          <p className="text-pretty">
            {d.records.length > 1 ? 'Its DNS needs these records, one for each node:' : 'Its DNS needs this record:'}
          </p>
          <DnsRecords of={d.hostname} records={d.records} />
          {hidden ? (
            <p className="text-pretty text-muted-foreground">
              Only your own network reaches {d.records.length > 1 ? 'those addresses' : 'that address'}, and Let's Encrypt can't. If a router sends ports 80
              and 443 on to the cluster, use the router's public address in the record.
            </p>
          ) : null}
        </div>
      ) : null}
      {d.dns && d.dns.leads !== 'here' && d.status !== 'off' && d.status !== 'ready' && canChange ? (
        <Button
          size="sm"
          variant="outline"
          className="self-start aria-disabled:opacity-50"
          aria-disabled={check.isPending}
          onClick={() =>
            !check.isPending &&
            check.mutate(
              { domainId: d.id },
              {
                onSuccess: () => onChanged(`Looking up ${d.hostname} again.`),
                onError: (err: Error) => onChanged(`Couldn't look ${d.hostname} up. ${err.message}`),
              },
            )
          }
        >
          Check DNS now
          {/* Several can need it, each with a button of its own */}
          <span className="sr-only">for {d.hostname}</span>
        </Button>
      ) : null}
      <ChangePort ref={portRef} domain={d} service={service} onChanged={() => onChanged(`Changed where ${d.hostname} leads.`)} />
      <RemoveDomain ref={removeRef} domain={d} service={service} onRemoved={onRemoved} />
    </li>
  )
}

/** What private certificates take: the authority that gives them, trusted by whoever visits, with its certificate to download. */
export function Authority({ clusterName, certificate }: { clusterName: string; certificate: string }) {
  return (
    <div className="flex flex-col items-start gap-2 text-sm">
      <p className="text-pretty text-muted-foreground">
        Browsers warn about certificates from {clusterName}'s own authority until the device trusts it. Download its certificate, and add it to the
        device's trusted authorities.
      </p>
      <Button size="sm" variant="outline" onClick={() => downloadText(`${clusterName}-authority.pem`, certificate)}>
        Download the authority's certificate
      </Button>
    </div>
  )
}
