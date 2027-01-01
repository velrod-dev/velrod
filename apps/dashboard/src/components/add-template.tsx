import { useSuspenseQuery } from '@tanstack/react-query'
import { useId, useState, type Ref } from 'react'
import { flushSync } from 'react-dom'
import { useCreateFromTemplate, type Project, type Service, type Template, type TemplateCategory } from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { ChoiceGroup } from '@/components/choice-group'
import { ConfirmDialog, type ConfirmDialogHandle } from '@/components/confirm-dialog'
import { TextField } from '@/components/form-field'
import { NativeSelectOption } from '@/components/ui/native-select'
import { Picker, VolumePlaceFields, type FormField } from '@/components/volume-fields'
import { useApiForm } from '@/hooks/use-api-form'
import { useRefreshServices } from '@/hooks/use-refresh-services'
import { hostnameFor } from '@/lib/services'
import { freeName, templatesQuery } from '@/lib/templates'
import { volumeLabels, volumePlaceOf } from '@/lib/volumes'

// Before the names of the fields that say where its data goes, as the API has them
const volume = 'volume.'

const words: Record<TemplateCategory, { one: string; legend: string; intro: string }> = {
  databases: { one: 'database', legend: 'Database', intro: 'It comes with a password, encryption and a volume for its data.' },
  buckets: { one: 'bucket', legend: 'Bucket', intro: 'Private files for your services, over the S3 API. It comes with a key and a volume.' },
}

/**
 * The dialog that adds a service made from a template of the category to the project: which one and its version, where there's
 * a choice, its name, and where its data goes. It's staged.
 */
export function AddTemplate({
  ref,
  category,
  project,
  services,
  onAdded,
}: {
  ref: Ref<ConfirmDialogHandle>
  category: TemplateCategory
  project: Project
  services: Service[]
  onAdded: (service: Service) => void
}) {
  const { data: templates } = useSuspenseQuery(templatesQuery(category))
  const { one, legend, intro } = words[category]
  const create = useCreateFromTemplate()
  const refresh = useRefreshServices(project.id)
  const form = useApiForm<string>({ name: 'Name', version: 'The version', ...volumeLabels(volume) })
  const id = useId()
  // A new set of fields each time it's opened
  const [opened, setOpened] = useState(0)
  return (
    <ConfirmDialog
      ref={ref}
      title={`Add a ${one}`}
      intro={intro}
      confirm={`Add ${one}`}
      pendingLabel="Adding…"
      errorTitle="It wasn't added."
      formId={`${id}-form`}
      onOpen={() => {
        form.reset()
        // At once, as the dialog opens on the first of them
        flushSync(() => setOpened((n) => n + 1))
      }}
      onConfirm={() =>
        form.submit(async (values) => {
          const text = (name: string) => String(values.get(name) ?? '').trim()
          const res = await create.mutateAsync({
            projectId: project.id,
            // A category's only template is the one it makes, with nothing to pick
            data: { template: text('template') || templates[0].id, version: text('version') || undefined, name: text('name'), volume: volumePlaceOf(values, volume) },
          })
          return successData(res).items[0]
        })
      }
      onDone={(service) => {
        refresh()
        onAdded(service)
        // Back to the canvas, for the next one, or to deploy them
        document.getElementById('services-heading')?.focus()
      }}
    >
      <form id={`${id}-form`} ref={form.formRef} aria-label={`New ${one}`} onSubmit={(e) => e.preventDefault()}>
        {opened > 0 ? <TemplateFields key={opened} id={id} legend={legend} templates={templates} projectId={project.id} services={services} field={form.field} /> : null}
        <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
      </form>
    </ConfirmDialog>
  )
}

function TemplateFields({
  id,
  legend,
  templates,
  projectId,
  services,
  field,
}: {
  id: string
  legend: string
  templates: Template[]
  projectId: string
  services: Service[]
  field: FormField
}) {
  const [chosen, setChosen] = useState(templates[0].id)
  const template = templates.find((t) => t.id === chosen)!
  // Follows the template until someone types their own
  const [typed, setTyped] = useState<string>()
  const name = typed ?? freeName(template.serviceName, services)
  return (
    <div className="flex flex-col gap-5">
      {templates.length > 1 ? (
        <>
          <ChoiceGroup
            id={`${id}-template`}
            name="template"
            legend={legend}
            choices={templates.map((t) => ({ value: t.id, label: t.name, description: t.summary }))}
            defaultValue={chosen}
            onChoose={setChosen}
            className="sm:grid-cols-2"
          />
          <Picker key={template.id} id={`${id}-version`} name="version" label="Version" hint="It can't change later." {...field('version')}>
            {template.versions.map((v, i) => (
              <NativeSelectOption key={v} value={v}>
                {template.name} {v}
                {i === 0 && template.versions.length > 1 ? ', recommended' : ''}
              </NativeSelectOption>
            ))}
          </Picker>
        </>
      ) : null}
      <TextField
        id={`${id}-name`}
        name="name"
        label="Name"
        hint={
          name.trim() ? (
            <>
              The project's other services reach it at <span className="font-mono text-xs wrap-anywhere">{hostnameFor(name)}</span>.
            </>
          ) : (
            'Its address in the project comes from it.'
          )
        }
        maxLength={63}
        autoComplete="off"
        constraintMessage="Enter a name of up to 63 characters."
        value={name}
        onChange={(e) => setTyped(e.currentTarget.value)}
        {...field('name')}
      />
      <VolumePlaceFields id={`${id}-volume`} prefix={volume} projectId={projectId} field={field} />
    </div>
  )
}
