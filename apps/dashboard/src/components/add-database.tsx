import { useSuspenseQuery } from '@tanstack/react-query'
import { useId, useState, type Ref } from 'react'
import { flushSync } from 'react-dom'
import { useCreateFromTemplate, type Project, type Service, type Template } from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { ChoiceGroup } from '@/components/choice-group'
import { ConfirmDialog, type ConfirmDialogHandle } from '@/components/confirm-dialog'
import { TextField } from '@/components/form-field'
import { NativeSelectOption } from '@/components/ui/native-select'
import { Picker, VolumePlaceFields, type FormField } from '@/components/volume-fields'
import { useApiForm } from '@/hooks/use-api-form'
import { useRefreshServices } from '@/hooks/use-refresh-services'
import { hostnameFor } from '@/lib/services'
import { databasesQuery, freeName } from '@/lib/templates'
import { volumeLabels, volumePlaceOf } from '@/lib/volumes'

// Before the names of the fields that say where its data goes, as the API has them
const volume = 'volume.'

/** The dialog that adds a database to the project: which one, its version and name, and where its data goes. It's staged. */
export function AddDatabase({
  ref,
  project,
  services,
  onAdded,
}: {
  ref: Ref<ConfirmDialogHandle>
  project: Project
  services: Service[]
  onAdded: (service: Service) => void
}) {
  const { data: databases } = useSuspenseQuery(databasesQuery())
  const create = useCreateFromTemplate()
  const refresh = useRefreshServices(project.id)
  const form = useApiForm<string>({ name: 'Name', version: 'The version', ...volumeLabels(volume) })
  const id = useId()
  // A new set of fields each time it's opened
  const [opened, setOpened] = useState(0)
  return (
    <ConfirmDialog
      ref={ref}
      title="Add a database"
      intro="It comes with a password, encryption and a volume for its data."
      confirm="Add database"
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
            data: { template: text('template'), version: text('version'), name: text('name'), volume: volumePlaceOf(values, volume) },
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
      <form id={`${id}-form`} ref={form.formRef} aria-label="New database" onSubmit={(e) => e.preventDefault()}>
        {opened > 0 ? <DatabaseFields key={opened} id={id} databases={databases} projectId={project.id} services={services} field={form.field} /> : null}
        <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
      </form>
    </ConfirmDialog>
  )
}

function DatabaseFields({
  id,
  databases,
  projectId,
  services,
  field,
}: {
  id: string
  databases: Template[]
  projectId: string
  services: Service[]
  field: FormField
}) {
  const [chosen, setChosen] = useState(databases[0].id)
  const database = databases.find((d) => d.id === chosen)!
  // Follows the database until someone types their own
  const [typed, setTyped] = useState<string>()
  const name = typed ?? freeName(database.serviceName, services)
  return (
    <div className="flex flex-col gap-5">
      <ChoiceGroup
        id={`${id}-template`}
        name="template"
        legend="Database"
        choices={databases.map((d) => ({ value: d.id, label: d.name, description: d.summary }))}
        defaultValue={chosen}
        onChoose={setChosen}
        className="sm:grid-cols-2"
      />
      <Picker key={database.id} id={`${id}-version`} name="version" label="Version" hint="It can't change later." {...field('version')}>
        {database.versions.map((v, i) => (
          <NativeSelectOption key={v} value={v}>
            {database.name} {v}
            {i === 0 && database.versions.length > 1 ? ', recommended' : ''}
          </NativeSelectOption>
        ))}
      </Picker>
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
