import { useQueryClient } from '@tanstack/react-query'
import { useNavigate } from '@tanstack/react-router'
import { Trash2Icon } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import {
  getGetServiceQueryKey,
  getListAllServicesQueryKey,
  getListServicesQueryKey,
  useDeleteService,
  useUpdateService,
  type Project,
  type RegistryLogin,
  type Service,
} from '@/api/api.gen'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { CheckboxField, FormErrors, TextField } from '@/components/form-field'
import { Notice } from '@/components/notice'
import { ImageField, LoginFields, PortsField, RunFields } from '@/components/service-fields'
import { Button } from '@/components/ui/button'
import { useApiForm } from '@/hooks/use-api-form'
import { useImageInspection, useLoginFold } from '@/hooks/use-image-inspection'
import { draftOf, portLabels, settingsLabels, settingsOf, type SettingsDraft } from '@/lib/service-draft'
import { hostnameFor, type ProjectSearch } from '@/lib/services'

/**
 * The service's draft: its name, image and login, ports, health check and size. Saving changes nothing that runs
 * until it's deployed, so changes across several services can go out together. Then deleting it, for good.
 */
export function ServiceSettingsForm({ project, service }: { project: Project; service: Service }) {
  // Kept here, as the form starts afresh once what it saved comes back
  const [saved, setSaved] = useState('')
  return (
    <div className="flex flex-col gap-8 px-4 py-4">
      <Notice message={saved} />
      <SettingsForm key={JSON.stringify([service.name, service.settings, service.login])} project={project} service={service} onSaved={setSaved} />
      <DeleteService service={service} />
    </div>
  )
}

function SettingsForm({ project, service, onSaved }: { project: Project; service: Service; onSaved: (message: string) => void }) {
  const queryClient = useQueryClient()
  const update = useUpdateService()
  const [name, setName] = useState(service.name)
  const [draft, setDraft] = useState<SettingsDraft>(() => draftOf(service.settings))
  const [login, setLogin] = useState<RegistryLogin>({ username: '', password: '' })
  const [removeLogin, setRemoveLogin] = useState(false)
  const form = useApiForm({ ...settingsLabels, ...portLabels(draft.ports.length) })
  const newLogin = login.username && login.password ? login : undefined
  // Read once it's changed, as each read counts against a registry's allowance; a saved login can't be read back, so
  // a new one is used, or none
  const changed = draft.image.trim() !== service.settings.image || newLogin !== undefined
  const inspection = useImageInspection(changed ? draft.image : '', newLogin, project.environment.clusterId)
  const [loginOpen, setLoginOpen] = useLoginFold(inspection.problem?.kind === 'unauthorized')

  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    if (update.isPending) return
    form.start()
    update.mutate(
      {
        serviceId: service.id,
        data: {
          name: name.trim() !== service.name ? name.trim() : undefined,
          settings: settingsOf(draft),
          login: newLogin,
          removeLogin: removeLogin && !newLogin ? true : undefined,
        },
      },
      {
        onSuccess: () => {
          for (const queryKey of [
            getGetServiceQueryKey(service.id),
            getListServicesQueryKey(service.projectId),
            getListAllServicesQueryKey(),
          ]) {
            void queryClient.invalidateQueries({ queryKey })
          }
          onSaved('Saved. Deploy the changes for its replicas to get them.')
        },
        onError: form.fail,
      },
    )
  }

  const clear = form.field('name').onEdit
  const renamed = name.trim() !== '' && name.trim() !== service.name
  return (
    <form ref={form.formRef} onSubmit={submit} className="flex flex-col gap-6">
      <FormErrors title="Couldn't save the settings" errors={form.errors} />
      <TextField
        id="settings-name"
        name="name"
        label="Name"
        hint={
          renamed ? (
            <>
              Its address in the project stays <span className="font-mono text-xs">{service.hostname}</span>, not{' '}
              <span className="font-mono text-xs">{hostnameFor(name)}</span>, so nothing that reaches it breaks.
            </>
          ) : (
            "What it's called in the project."
          )
        }
        maxLength={63}
        autoComplete="off"
        constraintMessage="Enter a name of up to 63 characters."
        value={name}
        onChange={(e) => setName(e.currentTarget.value)}
        {...form.field('name')}
      />
      <ImageField
        id="settings-image"
        value={draft.image}
        onChange={(image) => setDraft((d) => ({ ...d, image }))}
        inspection={inspection}
        {...form.field('settings.image')}
      />
      <div className="flex flex-col gap-3">
        <LoginFields id="settings-login" open={loginOpen} onOpenChange={setLoginOpen} login={login} onChange={setLogin} saved={service.login} />
        {service.login && !newLogin ? (
          <CheckboxField
            id="settings-remove-login"
            name="removeLogin"
            label="Remove the saved login"
            hint="For an image that's public now."
            checked={removeLogin}
            onChange={setRemoveLogin}
          />
        ) : null}
      </div>
      <PortsField
        ports={draft.ports}
        onChange={(ports) => setDraft((d) => ({ ...d, ports }))}
        errors={Object.fromEntries(draft.ports.map((_, i) => [`settings.ports[${i}].number`, form.field(`settings.ports[${i}].number`).serverError]))}
        onEdit={clear}
      />
      <RunFields
        id="settings"
        draft={draft}
        onChange={(change) => setDraft((d) => ({ ...d, ...change }))}
        errors={Object.fromEntries(Object.keys(settingsLabels).map((k) => [k, form.field(k).serverError]))}
        onEdit={clear}
      />
      <Button type="submit" aria-disabled={update.isPending} className="self-start aria-disabled:opacity-50">
        {update.isPending ? 'Saving…' : 'Save settings'}
      </Button>
      <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
    </form>
  )
}

// Deletes the service's objects on its cluster, its replicas first, then the service, which can't be undone
function DeleteService({ service }: { service: Service }) {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const remove = useDeleteService()
  return (
    <section aria-labelledby="delete-service-heading" className="flex flex-col gap-3 border-t pt-6">
      <h3 id="delete-service-heading" className="text-sm font-medium">
        Delete the service
      </h3>
      <p className="text-sm text-pretty text-muted-foreground">
        Its replicas stop, and Velrod deletes everything it made for it on the cluster, then the service with its
        releases.
      </p>
      <ConfirmDialog
        label={
          <>
            <Trash2Icon aria-hidden="true" />
            Delete {service.name}…
          </>
        }
        title={`Delete ${service.name}?`}
        intro={`Its replicas stop at once, and the project's other services can no longer reach ${service.hostname}. Its settings, variables and releases go too. It can't be undone.`}
        confirm={`Delete ${service.name}`}
        pendingLabel="Deleting…"
        destructive
        errorTitle={`Velrod didn't delete ${service.name}.`}
        onConfirm={() => remove.mutateAsync({ serviceId: service.id })}
        onDone={() => {
          void queryClient.invalidateQueries({ queryKey: getListServicesQueryKey(service.projectId) })
          void queryClient.invalidateQueries({ queryKey: getListAllServicesQueryKey() })
          // Back to the list, which shows it going
          void navigate({
            to: '/projects/$projectId',
            params: { projectId: service.projectId },
            search: (prev: ProjectSearch) => ({ ...prev, service: undefined, tab: undefined, release: undefined }),
            // The panel and its button go, so focus moves to the list, which shows the service going
          }).then(() => document.getElementById('services-heading')?.focus())
        }}
      />
    </section>
  )
}
