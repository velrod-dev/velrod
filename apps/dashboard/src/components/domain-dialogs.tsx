import { useId, useState, type Ref } from 'react'
import { useAddDomain, useRemoveDomain, useUpdateDomain, type Domain, type DomainCertificate, type Gateway, type Service } from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { CertificateChoice } from '@/components/certificates'
import { ChoiceGroup } from '@/components/choice-group'
import { ConfirmDialog, type ConfirmDialogHandle } from '@/components/confirm-dialog'
import { TextField } from '@/components/form-field'
import { Deploy } from '@/components/operate'
import { Field, FieldDescription, FieldLabel } from '@/components/ui/field'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { useApiForm } from '@/hooks/use-api-form'
import { identifierInput } from '@/lib/forms'
import { fieldSelect } from '@/lib/styles'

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
        className={fieldSelect}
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
        intro="Visitors reach the service there over HTTPS, without a deploy."
        confirm="Add domain"
        pendingLabel="Adding…"
        errorTitle="It wasn't added."
        formId={`${id}-form`}
        onOpen={() => {
          form.reset()
          setHow(base ? 'generated' : 'own')
        }}
        onConfirm={() =>
          form.submit((values) =>
            add.mutateAsync({
              serviceId: service.id,
              data: {
                port: portOf(values),
                ...(how === 'own' && { hostname: String(values.get('hostname')).trim(), certificate: values.get('certificate') as DomainCertificate }),
              },
            }),
          )
        }
        onDone={(res) => onAdded(successData(res))}
      >
        <form id={`${id}-form`} ref={form.formRef} aria-label={`Add a domain to ${service.name}`} onSubmit={(e) => e.preventDefault()} className="flex flex-col gap-5">
          {base ? (
            <ChoiceGroup<How>
              id={`${id}-how`}
              name="how"
              legend="Which domain"
              defaultValue="generated"
              onChoose={setHow}
              choices={[
                {
                  value: 'generated',
                  label: 'Generate one',
                  description: `One under ${base.domain}, which works ${base.dns?.leads === 'here' ? 'within a minute' : 'once that has its DNS records'}.`,
                },
                { value: 'own', label: 'Use my own', description: 'Any domain whose DNS you can change.' },
              ]}
            />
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
              <CertificateChoice id={`${id}-certificate`} defaultValue={gateway.suggestedCertificate} />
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
  const form = useApiForm({ port: 'The port' })
  const id = useId()
  return (
    <ConfirmDialog
      ref={ref}
      title={`Change where ${domain.hostname} leads`}
      intro="It changes at once, with no deploy."
      confirm="Change port"
      pendingLabel="Changing…"
      errorTitle="It didn't change."
      formId={`${id}-form`}
      onOpen={form.reset}
      onConfirm={() => form.submit((values) => update.mutateAsync({ domainId: domain.id, data: { port: portOf(values) } }))}
      onDone={onChanged}
    >
      <form id={`${id}-form`} ref={form.formRef} aria-label={`Change where ${domain.hostname} leads`} onSubmit={(e) => e.preventDefault()}>
        <PortField id={id} service={service} defaultValue={domain.port} />
        <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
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
      intro={`Visitors stop reaching ${service.name} there at once, and its certificate is deleted. The service keeps running.`}
      confirm="Remove domain"
      pendingLabel="Removing…"
      destructive
      errorTitle="It wasn't removed."
      onConfirm={() => remove.mutateAsync({ domainId: domain.id })}
      onDone={onRemoved}
    />
  )
}
