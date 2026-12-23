import { useQueryClient } from '@tanstack/react-query'
import { useId, useRef, useState } from 'react'
import {
  getListAllServicesQueryKey,
  useRemoveBaseDomain,
  useSetBaseDomain,
  type Cluster,
  type DomainCertificate,
  type Gateway,
} from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { DnsRecords } from '@/components/dns-records'
import { CertificateChoice } from '@/components/domain-dialogs'
import { TextField } from '@/components/form-field'
import { Notice } from '@/components/notice'
import { Operate } from '@/components/operate'
import { StateBadge } from '@/components/state-badge'
import { useApiForm } from '@/hooks/use-api-form'
import { plural } from '@/lib/clusters'
import { dnsState, likelyCertificate } from '@/lib/domains'
import { identifierInput, validForm } from '@/lib/forms'
import { gatewayQuery } from '@/lib/gateway'

/** The domain services' generated ones go under: where its DNS leads, the records it needs, and setting or removing it. */
export function BaseDomain({ cluster, gateway }: { cluster: Cluster; gateway: Gateway }) {
  const queryClient = useQueryClient()
  const headingRef = useRef<HTMLHeadingElement>(null)
  const [notice, setNotice] = useState('')
  const base = gateway.baseDomain
  const state = dnsState(base?.dns)

  // The domains under it move or go with it, wherever services show
  const changed = (g: Gateway, message: string) => {
    queryClient.setQueryData(gatewayQuery(cluster.id).queryKey, g)
    void queryClient.invalidateQueries({ queryKey: getListAllServicesQueryKey() })
    setNotice(message)
  }

  return (
    <section aria-labelledby="base-domain-heading" className="flex flex-col gap-2">
      <h3 id="base-domain-heading" ref={headingRef} tabIndex={-1} className="font-medium outline-none">
        Base domain
      </h3>
      <Notice message={notice} />
      {base ? (
        <>
          <p className="flex flex-wrap items-center gap-x-3 gap-y-1">
            <span className="font-mono text-[0.8125rem] wrap-anywhere">{base.domain}</span>
            <StateBadge state={state} />
          </p>
          {state.detail ? <p className="text-pretty text-muted-foreground">{state.detail}</p> : null}
          <p className="text-pretty text-muted-foreground">
            {base.generated > 0 ? `${plural(base.generated, 'generated domain is', 'generated domains are')} under it.` : 'No generated domains are under it yet.'}{' '}
            {base.dns?.leads === 'here'
              ? 'A new one works within a minute.'
              : base.records.length > 1
                ? 'With these DNS records, one for each node, every domain under it leads here:'
                : 'With this DNS record, every domain under it leads here:'}
          </p>
          {base.dns?.leads === 'here' ? null : <DnsRecords of={base.domain} records={base.records} />}
        </>
      ) : (
        <p className="text-pretty text-muted-foreground">
          With one, Velrod generates a domain for a service at a click, such as web-shop.apps.example.com, and one DNS record leads them all here. Without
          one, each service takes a domain of its own.
        </p>
      )}
      <Operate>
        <div className="flex flex-wrap gap-2">
          <SetBase cluster={cluster} gateway={gateway} onDone={changed} />
          {base ? (
            <RemoveBase
              cluster={cluster}
              gateway={gateway}
              onDone={(g, message) => {
                changed(g, message)
                headingRef.current?.focus()
              }}
            />
          ) : null}
        </div>
      </Operate>
    </section>
  )
}

type Done = (gateway: Gateway, message: string) => void

function SetBase({ cluster, gateway, onDone }: { cluster: Cluster; gateway: Gateway; onDone: Done }) {
  const set = useSetBaseDomain()
  const form = useApiForm({ domain: 'The domain', certificate: 'The certificate' })
  const id = useId()
  const base = gateway.baseDomain
  const title = base ? `Change ${cluster.name}'s base domain` : `Set a base domain for ${cluster.name}`
  return (
    <ConfirmDialog
      label={base ? 'Change base domain' : 'Set base domain'}
      title={title}
      intro="Services' generated domains go under it."
      confirm={base ? 'Change base domain' : 'Set base domain'}
      pendingLabel="Saving…"
      errorTitle="It wasn't saved."
      onOpen={() => {
        form.formRef.current?.reset()
        form.field('domain').onEdit('domain')
        form.start()
      }}
      onConfirm={() => {
        const values = validForm(form.formRef.current)
        if (!values) return undefined
        return set
          .mutateAsync({
            clusterId: cluster.id,
            data: { domain: String(values.get('domain')).trim(), certificate: values.get('certificate') as DomainCertificate },
          })
          .catch((err: Error) => {
            form.fail(err)
            throw err
          })
      }}
      onDone={(res) => {
        const g = successData(res)
        onDone(g, `Generated domains go under ${g.baseDomain?.domain} now.`)
      }}
    >
      <form ref={form.formRef} aria-label={title} onSubmit={(e) => e.preventDefault()} className="flex flex-col gap-5">
        <TextField
          id={`${id}-domain`}
          name="domain"
          label="Base domain"
          hint="One you can add a wildcard DNS record under, such as apps.example.com."
          defaultValue={base?.domain}
          maxLength={255}
          inputMode="url"
          enterKeyHint="done"
          {...identifierInput}
          constraintMessage="Enter a domain, such as apps.example.com."
          {...form.field('domain')}
        />
        <CertificateChoice id={`${id}-certificate`} defaultValue={base?.certificate ?? likelyCertificate(gateway)} />
        {base && base.generated > 0 ? (
          <p className="text-pretty">
            Under another domain, {plural(base.generated, 'generated domain moves', 'generated domains move')} there at once, and{' '}
            {base.generated === 1 ? 'stops' : 'stop'} working under {base.domain}.
          </p>
        ) : null}
        <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
      </form>
    </ConfirmDialog>
  )
}

function RemoveBase({ cluster, gateway, onDone }: { cluster: Cluster; gateway: Gateway; onDone: Done }) {
  const remove = useRemoveBaseDomain()
  const { domain, generated } = gateway.baseDomain!
  return (
    <ConfirmDialog
      label="Remove"
      title={`Remove ${domain}?`}
      intro={
        generated > 0
          ? `${plural(generated, 'generated domain goes', 'generated domains go')} with it, and visitors stop reaching services there at once. Domains of your own stay.`
          : 'No generated domains are under it. Domains of your own stay.'
      }
      confirm="Remove base domain"
      pendingLabel="Removing…"
      destructive
      errorTitle="It wasn't removed."
      onConfirm={() => remove.mutateAsync({ clusterId: cluster.id })}
      onDone={(res) => onDone(successData(res), `Removed ${domain}.`)}
    />
  )
}
