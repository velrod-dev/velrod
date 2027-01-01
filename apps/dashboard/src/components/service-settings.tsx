import { useNavigate } from '@tanstack/react-router'
import { Trash2Icon } from 'lucide-react'
import { useState, type ReactNode } from 'react'
import { useUpdateService, type NodeSummary, type Project, type Service, type ServiceUpdate } from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { BucketKey } from '@/components/bucket-connect'
import { DeleteServiceDialog } from '@/components/delete-service'
import { CheckboxField, FormErrors, TextField } from '@/components/form-field'
import { Notice } from '@/components/notice'
import { CommandFields, HealthField, ImageField, LoginFields, OutsideField, PortsField, ResourceFields } from '@/components/service-fields'
import { ServiceNode } from '@/components/service-node'
import { SettingsLayout, SettingsSection } from '@/components/settings-section'
import { Button } from '@/components/ui/button'
import { useApiForm } from '@/hooks/use-api-form'
import { useImageInspection, useLoginFold, useRegistryLogin } from '@/hooks/use-image-inspection'
import { useRefreshServices } from '@/hooks/use-refresh-services'
import { keySection } from '@/lib/buckets'
import { draftOf, portLabels, settingsLabels, settingsOf, settingsSections as sections, type SettingsDraft } from '@/lib/service-draft'
import { hostnameFor, type ProjectSearch } from '@/lib/services'
import { largestNode } from '@/lib/sizes'
import { templated } from '@/lib/templates'
import { nodeSection, tiedNode } from '@/lib/volumes'

// What of its settings a service's template leaves to people
const sectionsOf = (s: Service) =>
  s.database ? [sections.general, sections.network, sections.resources] : s.bucket ? [sections.general, sections.resources, keySection] : Object.values(sections)

const deleting = { id: 'settings-delete', title: 'Delete' }

/**
 * The service's draft, in sections: its name, where its image comes from, how it's reached, its size and commands.
 * Saving stages them: nothing that runs changes until they're deployed, with those of the project's other services. Then
 * the node its volumes tie it to, if any, and deleting it, for good.
 */
export function ServiceSettingsForm({ project, service, nodes }: { project: Project; service: Service; nodes: NodeSummary[] }) {
  const [saved, setSaved] = useState('')
  const refresh = useRefreshServices(project.id)
  // The form starts afresh once what it saved comes back, so what it said is kept here
  const version = JSON.stringify([service.name, service.settings, service.login])
  const form = { project, service, nodes, onSaved: setSaved }
  const node = service.deleting ? undefined : tiedNode(service)
  return (
    <SettingsLayout sections={[...sectionsOf(service), ...(node ? [nodeSection] : []), deleting]}>
      <Notice message={saved} />
      {templated(service) ? <TemplateSettings key={version} {...form} /> : <ImageSettings key={version} {...form} />}
      {service.bucket && !service.deleting ? <BucketKey service={service} onSaved={setSaved} /> : null}
      {node ? (
        <ServiceNode
          service={service}
          node={node}
          onSaved={(message) => {
            setSaved(message)
            refresh(service.id)
          }}
        />
      ) : null}
      <DeleteService service={service} />
    </SettingsLayout>
  )
}

type FormProps = { project: Project; service: Service; nodes: NodeSummary[]; onSaved: (message: string) => void }

// What every service's settings form holds: its name and settings as they're edited, and saving them, with whatever else of
// it is given
function useSettingsForm({ project, service, onSaved }: Omit<FormProps, 'nodes'>) {
  const refresh = useRefreshServices(project.id)
  const update = useUpdateService()
  const [name, setName] = useState(service.name)
  const [draft, setDraft] = useState<SettingsDraft>(() => draftOf(service.settings))
  const form = useApiForm({ ...settingsLabels, ...portLabels(draft.ports.length) })
  const change = (to: Partial<SettingsDraft>) => setDraft((d) => ({ ...d, ...to }))

  const save = (also: Pick<ServiceUpdate, 'login' | 'removeLogin'> = {}) => {
    if (update.isPending) return
    form.start()
    update.mutate(
      {
        serviceId: service.id,
        data: { name: name.trim() !== service.name ? name.trim() : undefined, settings: settingsOf(draft), ...also },
      },
      {
        onSuccess: (res) => {
          refresh(service.id)
          onSaved(successData(res).staged ? 'Saved and staged. Deploy to apply it.' : 'Saved. There is nothing to deploy.')
        },
        onError: form.fail,
      },
    )
  }
  const fields = {
    id: 'settings',
    draft,
    onChange: change,
    errors: Object.fromEntries(Object.keys(settingsLabels).map((k) => [k, form.field(k).serverError])),
    onEdit: form.field('name').onEdit,
  }
  return { service, name, setName, draft, change, form, save, saving: update.isPending, fields }
}

type Editing = ReturnType<typeof useSettingsForm>

// The form around its sections, with what went wrong above them, its name first, and Save in reach wherever it's scrolled to
function SettingsForm({ editing: { service, name, setName, form, saving }, onSubmit, children }: { editing: Editing; onSubmit: () => void; children: ReactNode }) {
  const renamed = name.trim() !== '' && name.trim() !== service.name
  return (
    <form
      ref={form.formRef}
      aria-label={`${service.name}'s settings`}
      onSubmit={(e) => {
        e.preventDefault()
        onSubmit()
      }}
      className="flex flex-col gap-6"
    >
      <FormErrors title="Couldn't save the settings" errors={form.errors} />
      <SettingsSection {...sections.general}>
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
              "A new name shows right away, with no deploy."
            )
          }
          maxLength={63}
          autoComplete="off"
          constraintMessage="Enter a name of up to 63 characters."
          value={name}
          onChange={(e) => setName(e.currentTarget.value)}
          {...form.field('name')}
        />
      </SettingsSection>
      {children}
      <div className="sticky bottom-0 z-10 -mx-4 border-t bg-background px-4 py-3 @2xl:mx-0 @2xl:px-0">
        <Button type="submit" aria-disabled={saving} className="aria-disabled:opacity-50">
          {saving ? 'Saving…' : 'Save'}
        </Button>
      </div>
      <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
    </form>
  )
}

function Resources({ editing: { service, fields }, nodes }: { editing: Editing; nodes: NodeSummary[] }) {
  return (
    <SettingsSection {...sections.resources} hint="The size and number of its replicas.">
      <ResourceFields {...fields} single={(service.settings.mounts ?? []).length > 0} node={largestNode(nodes)} />
    </SettingsSection>
  )
}

// Of one whose image, ports and commands are its template's
function TemplateSettings({ nodes, ...props }: FormProps) {
  const editing = useSettingsForm(props)
  const { database } = props.service
  return (
    <SettingsForm editing={editing} onSubmit={() => editing.save()}>
      {database ? (
        <SettingsSection {...sections.network} hint="How it's reached from outside the project.">
          <OutsideField database={database} ports={editing.draft.ports} onChange={(ports) => editing.change({ ports })} />
        </SettingsSection>
      ) : null}
      <Resources editing={editing} nodes={nodes} />
    </SettingsForm>
  )
}

function ImageSettings({ nodes, ...props }: FormProps) {
  const { project, service } = props
  const editing = useSettingsForm(props)
  const { draft, change, form, fields } = editing
  const login = useRegistryLogin()
  const [removeLogin, setRemoveLogin] = useState(false)
  const newLogin = login.given
  // Read once it's changed, as each read counts against a registry's allowance, with the login its deploy would use
  const changed = draft.image.trim() !== service.settings.image || newLogin !== undefined
  const savedLogin = service.login && !removeLogin
  const inspection = useImageInspection(changed ? draft.image : '', login, project.environment.clusterId, savedLogin ? service.id : undefined)
  const [loginOpen, setLoginOpen] = useLoginFold(inspection.problem?.kind === 'unauthorized')
  return (
    <SettingsForm editing={editing} onSubmit={() => editing.save({ login: newLogin, removeLogin: removeLogin && !newLogin ? true : undefined })}>
      <SettingsSection {...sections.source} hint="The image it runs.">
        <ImageField
          id="settings-image"
          value={draft.image}
          onChange={(image) => change({ image })}
          inspection={inspection}
          optional={service.settings.image === ''}
          {...form.field('settings.image')}
        />
        <div className="flex flex-col gap-3">
          <LoginFields id="settings-login" open={loginOpen} onOpenChange={setLoginOpen} login={login} saved={service.login} />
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
      </SettingsSection>
      <SettingsSection {...sections.network} hint="Its ports and health check.">
        <PortsField
          ports={draft.ports}
          onChange={(ports) => change({ ports })}
          errors={Object.fromEntries(draft.ports.map((_, i) => [`settings.ports[${i}].number`, form.field(`settings.ports[${i}].number`).serverError]))}
          onEdit={fields.onEdit}
        />
        <HealthField {...fields} />
      </SettingsSection>
      <Resources editing={editing} nodes={nodes} />
      <SettingsSection {...sections.commands} hint="What runs at start, and before each deploy.">
        <CommandFields {...fields} />
      </SettingsSection>
    </SettingsForm>
  )
}

// Deletes the service's objects on its cluster, its replicas first, then the service, which can't be undone
function DeleteService({ service }: { service: Service }) {
  const navigate = useNavigate()
  return (
    <SettingsSection
      {...deleting}
      hint="Deletes the service and its releases right away."
    >
      <div>
        <DeleteServiceDialog
          service={service}
          label={
            <>
              <Trash2Icon aria-hidden="true" />
              Delete {service.name}…
            </>
          }
          // Back to the canvas, which shows it going. The panel and its button go, so focus moves there too
          onDeleted={() =>
            void navigate({
              to: '/projects/$projectId',
              params: { projectId: service.projectId },
              search: (prev: ProjectSearch) => ({ ...prev, service: undefined, tab: undefined, release: undefined }),
            }).then(() => document.getElementById('services-heading')?.focus())
          }
        />
      </div>
    </SettingsSection>
  )
}
