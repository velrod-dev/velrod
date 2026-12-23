import { useId, useRef, useState, type Ref } from 'react'
import { useAddDomain, useRemoveDomain, useUpdateDomain, type Domain, type DomainCertificate, type Gateway, type Service } from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { ChoiceGroup, type Choice } from '@/components/choice-group'
import { ConfirmDialog, type ConfirmDialogHandle } from '@/components/confirm-dialog'
import { TextField } from '@/components/form-field'
import { Deploy } from '@/components/operate'
import { Field, FieldDescription, FieldLabel } from '@/components/ui/field'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { useApiForm } from '@/hooks/use-api-form'
import { useFieldValidity } from '@/hooks/use-field-validity'
import { likelyCertificate } from '@/lib/domains'
import { identifierInput, validForm } from '@/lib/forms'

// Whose certificate a domain gets, as radio cards
export function CertificateChoice({ id, defaultValue }: { id: string; defaultValue: DomainCertificate }) {
  const choices: Choice<DomainCertificate>[] = [
    {
      value: 'public',
      label: "Let's Encrypt",
      description: "For a domain on the internet. Every browser trusts it. Let's Encrypt has to reach the domain on port 80.",
    },
    {
      value: 'private',
      label: "The cluster's own authority",
      description: 'For a domain only your network reaches. Browsers warn about it until they trust the authority, whose certificate you can download.',
    },
  ]
  return <ChoiceGroup id={id} name="certificate" legend="Certificate from" choices={choices} defaultValue={defaultValue} />
}

// The port a domain leads to: the service's first, whichever that is, or one of the others
function PortField({ id, service, defaultValue }: { id: string; service: Service; defaultValue?: number }) {
  const [first, ...others] = service.settings.ports
  return (
    <Field>
      <FieldLabel htmlFor={id}>Port</FieldLabel>
      <FieldDescription id={`${id}-hint`}>Which of the service's ports visitors get to.</FieldDescription>
      <NativeSelect
        id={id}
        name="port"
        aria-describedby={`${id}-hint`}
        defaultValue={others.some((p) => p.number === defaultValue) ? defaultValue : ''}
        className="w-full"
      >
        <NativeSelectOption value="">{first.number}, or whichever is first</NativeSelectOption>
        {others.map((p) => (
          <NativeSelectOption key={p.number} value={p.number}>
            {p.number}
          </NativeSelectOption>
        ))}
      </NativeSelect>
    </Field>
  )
}

const portOf = (values: FormData) => Number(values.get('port')) || undefined

type How = 'own' | 'generated'

/** The button that gives the service a domain, and the dialog that asks which: one's own, or one Velrod generates. */
export function AddDomain({ service, gateway, onAdded }: { service: Service; gateway: Gateway; onAdded: (d: Domain) => void }) {
  const add = useAddDomain()
  const form = useApiForm({ hostname: 'The domain', port: 'The port', certificate: 'The certificate' })
  const id = useId()
  const base = gateway.baseDomain
  const [how, setHow] = useState<How>('own')
  return (
    <Deploy>
      <ConfirmDialog
        label="Add domain"
        title={`Add a domain to ${service.name}`}
        intro="Visitors reach the service at it over HTTPS, with no deploy."
        confirm="Add domain"
        pendingLabel="Adding…"
        errorTitle="It wasn't added."
        onOpen={() => {
          form.formRef.current?.reset()
          form.field('hostname').onEdit('hostname')
          form.start()
          setHow(base ? 'generated' : 'own')
        }}
        onConfirm={() => {
          const values = validForm(form.formRef.current)
          if (!values) return undefined
          const own = how === 'own'
          return add
            .mutateAsync({
              serviceId: service.id,
              data: {
                port: portOf(values),
                ...(own ? { hostname: String(values.get('hostname')).trim(), certificate: values.get('certificate') as DomainCertificate } : {}),
              },
            })
            .catch((err: Error) => {
              form.fail(err)
              throw err
            })
        }}
        onDone={(res) => onAdded(successData(res))}
      >
        <form ref={form.formRef} aria-label={`Add a domain to ${service.name}`} onSubmit={(e) => e.preventDefault()} className="flex flex-col gap-5">
          {base ? (
            <div onChange={(e) => (e.target as HTMLInputElement).name === 'how' && setHow((e.target as HTMLInputElement).value as How)}>
              <ChoiceGroup
                id={`${id}-how`}
                name="how"
                legend="Which domain"
                defaultValue="generated"
                choices={[
                  { value: 'generated', label: 'Generate one', description: base.dns?.leads === 'here' ? `One under ${base.domain}, which works within a minute.` : `One under ${base.domain}, which works once that has its DNS records.` },
                  { value: 'own', label: 'Use my own', description: 'Any domain whose DNS you can change.' },
                ]}
              />
            </div>
          ) : null}
          {how === 'own' ? (
            <>
              <TextField
                id={`${id}-hostname`}
                name="hostname"
                label="Domain"
                hint="Such as shop.example.com. Velrod shows the DNS record it needs next."
                maxLength={255}
                inputMode="url"
                enterKeyHint="done"
                {...identifierInput}
                constraintMessage="Enter a domain, such as shop.example.com."
                {...form.field('hostname')}
              />
              <CertificateChoice id={`${id}-certificate`} defaultValue={likelyCertificate(gateway)} />
            </>
          ) : null}
          {service.settings.ports.length > 1 ? <PortField id={`${id}-port`} service={service} /> : null}
          <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
        </form>
      </ConfirmDialog>
    </Deploy>
  )
}

/** The dialog that has a domain lead to another of its service's ports, which ref opens. */
export function ChangePort({
  ref,
  domain,
  service,
  onChanged,
}: {
  ref: Ref<ConfirmDialogHandle>
  domain: Domain
  service: Service
  onChanged: () => void
}) {
  const update = useUpdateDomain()
  const formRef = useRef<HTMLFormElement>(null)
  const announcerRef = useRef<HTMLDivElement>(null)
  useFieldValidity(formRef, announcerRef)
  const id = useId()
  return (
    <ConfirmDialog
      ref={ref}
      title={`Change where ${domain.hostname} leads`}
      intro="It changes at once, with no deploy."
      confirm="Change port"
      pendingLabel="Changing…"
      errorTitle="It didn't change."
      onOpen={() => formRef.current?.reset()}
      onConfirm={() => {
        const values = validForm(formRef.current)
        return values && update.mutateAsync({ domainId: domain.id, data: { port: portOf(values) } })
      }}
      onDone={onChanged}
    >
      <form ref={formRef} aria-label={`Change where ${domain.hostname} leads`} onSubmit={(e) => e.preventDefault()}>
        <PortField id={id} service={service} defaultValue={domain.port} />
        <div ref={announcerRef} aria-live="polite" className="sr-only" />
      </form>
    </ConfirmDialog>
  )
}

/** The dialog that takes a domain from its service, which ref opens. */
export function RemoveDomain({
  ref,
  domain,
  service,
  onRemoved,
}: {
  ref: Ref<ConfirmDialogHandle>
  domain: Domain
  service: Service
  onRemoved: () => void
}) {
  const remove = useRemoveDomain()
  return (
    <ConfirmDialog
      ref={ref}
      title={`Remove ${domain.hostname}?`}
      intro={`Visitors stop reaching ${service.name} at it at once, and its certificate is deleted. The service keeps running.`}
      confirm="Remove domain"
      pendingLabel="Removing…"
      destructive
      errorTitle="It wasn't removed."
      onConfirm={() => remove.mutateAsync({ domainId: domain.id })}
      onDone={onRemoved}
    />
  )
}
