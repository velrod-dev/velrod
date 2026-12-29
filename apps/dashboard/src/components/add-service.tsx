import { useNavigate } from '@tanstack/react-router'
import { useEffect, useState, type FormEvent } from 'react'
import { useCreateService, type NodeSummary, type Project, type Service } from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { DockedPanel } from '@/components/docked-panel'
import { FormErrors, TextField } from '@/components/form-field'
import { NewServiceVolume } from '@/components/new-service-volume'
import { PanelTabs } from '@/components/panel-tabs'
import { CommandFields, HealthField, ImageField, LoginFields, PortsField, ResourceFields } from '@/components/service-fields'
import { SettingsLayout, SettingsSection } from '@/components/settings-section'
import { Button } from '@/components/ui/button'
import { VariablesEditor } from '@/components/variables-editor'
import { useApiForm } from '@/hooks/use-api-form'
import { useImageInspection, useLoginFold, useRegistryLogin } from '@/hooks/use-image-inspection'
import { useRefreshServices } from '@/hooks/use-refresh-services'
import { useVariablesEditor } from '@/hooks/use-variables-editor'
import {
  newDraft,
  portFields,
  portLabels,
  portRow,
  settingsLabels,
  settingsOf,
  settingsSections as sections,
  type SettingsDraft,
} from '@/lib/service-draft'
import { hostnameFor, type NewServiceFrom, type ProjectSearch, type ServiceTab } from '@/lib/services'
import { largestNode } from '@/lib/sizes'
import { newServiceVolume, newVolumeOf, volumeLabels } from '@/lib/volumes'

/**
 * A new service of the project, docked beside the canvas, where its card lands, with the tabs it has from then on. Adding it
 * deploys nothing: it's staged, to go out with the project's other changes. Close, or Esc outside a field, puts focus back on
 * the canvas.
 */
export function AddServicePanel({
  project,
  nodes,
  from,
  tab,
  onAdded,
}: {
  project: Project
  nodes: NodeSummary[]
  // An empty one can wait for its image
  from: NewServiceFrom
  tab: ServiceTab
  onAdded: (service: Service) => void
}) {
  const refresh = useRefreshServices(project.id)
  const navigate = useNavigate()
  const create = useCreateService()
  const [name, setName] = useState('')
  const [draft, setDraft] = useState<SettingsDraft>(newDraft)
  const login = useRegistryLogin()
  const variables = useVariablesEditor()
  const inspection = useImageInspection(draft.image, login, project.environment.clusterId)
  // A registry that wants a login says so, so the login's fields open to take one
  const [loginOpen, setLoginOpen] = useLoginFold(inspection.problem?.kind === 'unauthorized')

  // Ports follow the image as it's read, none for one that couldn't be, until someone changes them
  const [portsEdited, setPortsEdited] = useState(false)
  const [imagePorts, setImagePorts] = useState<{ digest?: string; ports: SettingsDraft['ports'] }>({ ports: [] })
  const ports = portsEdited ? draft.ports : imagePorts.ports
  const settings = { ...draft, ports }
  const form = useApiForm<string>({ ...settingsLabels, ...portLabels(ports.length), ...volumeLabels(newServiceVolume), ...variables.labels })
  // Every field's server error goes once the person edits it
  const clear = form.field('name').onEdit
  const details = inspection.details
  if (!inspection.reading && details?.digest !== imagePorts.digest) {
    setImagePorts({ digest: details?.digest, ports: details?.ports.map((n) => portRow(String(n))) ?? [] })
    portFields(ports.length).forEach(clear)
  }

  // An image that says it keeps data gets a volume for it, unless someone decides otherwise
  const declared = details?.volumes ?? []
  const [volumeChosen, setVolumeChosen] = useState<boolean>()
  const withVolume = volumeChosen ?? declared.length > 0

  // Submitted before the image and its ports are read, the form waits for them, until it's edited. An image that couldn't
  // be read leaves it there, saying why, to be submitted again
  const unread = inspection.reading && !portsEdited
  const [submitted, setSubmitted] = useState(false)
  const waiting = submitted && unread
  const { formRef } = form
  const read = details !== undefined
  useEffect(() => {
    if (!submitted || unread) return
    if (read) formRef.current?.requestSubmit()
    else formRef.current?.reportValidity()
  }, [submitted, unread, read, formRef])

  const close = () => {
    void navigate({ to: '/projects/$projectId', params: { projectId: project.id }, search: (prev: ProjectSearch) => ({ ...prev, add: undefined, tab: undefined }) }).then(
      () => document.getElementById('services-heading')?.focus(),
    )
  }
  const portErrors = Object.fromEntries(
    ports.map((_, i) => [`settings.ports[${i}].number`, form.field(`settings.ports[${i}].number`).serverError]),
  )
  const hostname = name.trim() ? hostnameFor(name) : ''
  const firstPort = ports[0]?.number

  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    if (create.isPending) return
    login.finish()
    setSubmitted(unread)
    if (unread) return
    form.start()
    const volumes = withVolume ? [newVolumeOf(new FormData(e.currentTarget), newServiceVolume)] : undefined
    create.mutate(
      {
        projectId: project.id,
        data: { name: name.trim(), settings: settingsOf(settings), login: login.given, variables: variables.record(), volumes, deploy: false },
      },
      {
        onSuccess: (res) => {
          refresh()
          onAdded(successData(res))
          // Back to the canvas, for the next one, or to deploy them
          close()
        },
        onError: form.fail,
      },
    )
  }

  // A tab that's hidden can't show what's wrong in it, so the first field that needs something brings its own forward
  const onInvalid = (e: FormEvent<HTMLFormElement>) => {
    const field = e.target as HTMLElement
    if (!field.closest('[data-tab]')?.hasAttribute('hidden')) return
    // It can't take focus, which the browser would report as an error
    e.preventDefault()
    if (field !== e.currentTarget.querySelector('input:invalid, select:invalid, textarea:invalid')) return
    const owner = field.closest<HTMLElement>('[data-tab]')!.dataset.tab as ServiceTab
    void navigate({ to: '/projects/$projectId', params: { projectId: project.id }, search: (prev: ProjectSearch) => ({ ...prev, tab: owner }) }).then(() =>
      requestAnimationFrame(() => formRef.current?.reportValidity()),
    )
  }

  const errors = Object.fromEntries(Object.keys(settingsLabels).map((k) => [k, form.field(k).serverError]))
  const fields = {
    id: 'service',
    draft,
    onChange: (change: Partial<SettingsDraft>) => setDraft((d) => ({ ...d, ...change })),
    errors,
    onEdit: clear,
  }
  const later = notYet[tab]

  return (
    <DockedPanel
      title="Add a service"
      detail={
        <p className="text-sm text-pretty text-muted-foreground">
          To {project.name}'s namespace on {project.environment.clusterName}. It runs once you deploy the project's changes.
        </p>
      }
      onClose={close}
      nav={project.deleting ? null : <PanelTabs projectId={project.id} label="The new service's sections" shown={tab} first="settings" />}
    >
      {project.deleting ? (
        <p className="px-4 py-3 text-sm">{project.name} is being deleted, so it can't take new services.</p>
      ) : (
        <form
          ref={formRef}
          aria-label="New service"
          onSubmit={submit}
          onInput={() => setSubmitted(false)}
          onInvalidCapture={onInvalid}
          className="flex flex-1 flex-col"
        >
          {/* Every tab's fields stay in the form, whichever shows */}
          <div className="flex-1">
            {form.errors.length > 0 ? (
              <div className="px-4 pt-4">
                <FormErrors title="Couldn't add the service" errors={form.errors} />
              </div>
            ) : null}
            <div data-tab="settings" hidden={tab !== 'settings'}>
              <SettingsLayout sections={Object.values(sections)}>
                <SettingsSection {...sections.general}>
                  <TextField
                    id="service-name"
                    name="name"
                    label="Name"
                    hint={
                      hostname ? (
                        <>
                          The project's other services reach it at{' '}
                          <span className="font-mono text-xs wrap-anywhere">
                            {hostname}
                            {firstPort ? `:${firstPort}` : ''}
                          </span>
                          .
                        </>
                      ) : (
                        "Its address in the project comes from it."
                      )
                    }
                    maxLength={63}
                    autoComplete="off"
                    placeholder="Web API"
                    constraintMessage="Enter a name of up to 63 characters."
                    value={name}
                    onChange={(e) => setName(e.currentTarget.value)}
                    {...form.field('name')}
                  />
                </SettingsSection>
                <SettingsSection
                  {...sections.source}
                  hint={from === 'empty' ? "The image it runs. You can add it later." : 'The image it runs.'}
                >
                  <ImageField
                    id="service-image"
                    value={draft.image}
                    onChange={(image) => setDraft((d) => ({ ...d, image }))}
                    inspection={inspection}
                    optional={from === 'empty'}
                    {...form.field('settings.image')}
                  />
                  <LoginFields id="service-login" open={loginOpen} onOpenChange={setLoginOpen} login={login} />
                </SettingsSection>
                <SettingsSection {...sections.network} hint="Its ports and health check.">
                  <PortsField
                    ports={ports}
                    onChange={(edited) => {
                      setSubmitted(false)
                      setPortsEdited(true)
                      setDraft((d) => ({ ...d, ports: edited }))
                    }}
                    errors={portErrors}
                    onEdit={clear}
                  />
                  <HealthField {...fields} />
                </SettingsSection>
                <SettingsSection {...sections.resources} hint="The size and number of its replicas.">
                  <ResourceFields {...fields} single={withVolume} node={largestNode(nodes)} />
                </SettingsSection>
                <SettingsSection {...sections.commands} hint="What runs at start, and before each deploy.">
                  <CommandFields {...fields} />
                </SettingsSection>
              </SettingsLayout>
            </div>
            <div data-tab="variables" hidden={tab !== 'variables'} className="px-4 py-4">
              <VariablesEditor editing={variables} refers={{ projectId: project.id }} field={form.field} />
            </div>
            <div data-tab="volumes" hidden={tab !== 'volumes'} className="px-4 py-4">
              <NewServiceVolume projectId={project.id} declared={declared} checked={withVolume} onChange={setVolumeChosen} field={form.field} />
            </div>
            {later ? <p className="px-4 py-4 text-sm text-pretty text-muted-foreground">{later}</p> : null}
          </div>
          {/* In reach on every tab. Secondary first, so the primary action sits at the end of the row, as in dialogs */}
          <div className="sticky bottom-0 z-10 flex flex-wrap gap-2 border-t bg-background px-4 py-3">
            <Button type="button" variant="outline" onClick={close}>
              Cancel
            </Button>
            {/* Not disabled while it's added, which would drop focus: a second submit waits instead */}
            <Button type="submit" aria-disabled={create.isPending || waiting} className="aria-disabled:opacity-50">
              {create.isPending ? 'Adding the service…' : waiting ? 'Reading the image…' : 'Add service'}
            </Button>
          </div>
          <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
        </form>
      )}
    </DockedPanel>
  )
}

// What the tabs with nothing to fill in will have
const notYet: Partial<Record<ServiceTab, string>> = {
  overview: 'How it runs shows here once the service is added: its address, domains, replicas and what happened to it.',
  releases: 'No releases yet. Deploying the project makes the first.',
  metrics: 'What its replicas use shows here once they run.',
  logs: 'What its replicas print shows here once they run.',
}
