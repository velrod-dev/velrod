import { useNavigate } from '@tanstack/react-router'
import { useEffect, useState, type FormEvent } from 'react'
import { useCreateService, type Project } from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { DockedPanel } from '@/components/docked-panel'
import { EnvField } from '@/components/env-field'
import { FormErrors, TextField } from '@/components/form-field'
import { NewServiceVolume } from '@/components/new-service-volume'
import { ImageField, LoginFields, PortsField, RunFields } from '@/components/service-fields'
import { Button } from '@/components/ui/button'
import { useApiForm } from '@/hooks/use-api-form'
import { useImageInspection, useLoginFold, useRegistryLogin } from '@/hooks/use-image-inspection'
import { useRefreshServices } from '@/hooks/use-refresh-services'
import { parseEnv } from '@/lib/env'
import { newDraft, portFields, portLabels, portRow, settingsLabels, settingsOf, type SettingsDraft } from '@/lib/service-draft'
import { hostnameFor, type ProjectSearch } from '@/lib/services'
import { reference } from '@/lib/variables'
import { newServiceVolume, newVolumeOf, volumeLabels } from '@/lib/volumes'

/**
 * A new service of the project, from an image, deployed as soon as it's added: docked beside the canvas, where its card
 * lands. Close, or Esc outside a field, puts focus back on the canvas.
 */
export function AddServicePanel({ project }: { project: Project }) {
  const refresh = useRefreshServices(project.id)
  const navigate = useNavigate()
  const create = useCreateService()
  const [name, setName] = useState('')
  const [draft, setDraft] = useState<SettingsDraft>(newDraft)
  const login = useRegistryLogin()
  const [env, setEnv] = useState('')
  const inspection = useImageInspection(draft.image, login, project.environment.clusterId)
  // A registry that wants a login says so, so the login's fields open to take one
  const [loginOpen, setLoginOpen] = useLoginFold(inspection.problem?.kind === 'unauthorized')

  // Ports follow the image as it's read, none for one that couldn't be, until someone changes them
  const [portsEdited, setPortsEdited] = useState(false)
  const [imagePorts, setImagePorts] = useState<{ digest?: string; ports: SettingsDraft['ports'] }>({ ports: [] })
  const ports = portsEdited ? draft.ports : imagePorts.ports
  const settings = { ...draft, ports }
  const form = useApiForm({ ...settingsLabels, ...portLabels(ports.length), ...volumeLabels(newServiceVolume) })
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
    void navigate({ to: '/projects/$projectId', params: { projectId: project.id }, search: (prev: ProjectSearch) => ({ ...prev, add: undefined }) }).then(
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
        data: { name: name.trim(), settings: settingsOf(settings), login: login.given, variables: parseEnv(env).variables, volumes },
      },
      {
        onSuccess: (res) => {
          refresh()
          // Its first release is on the way, whose log the Releases tab follows
          void navigate({
            to: '/projects/$projectId',
            params: { projectId: project.id },
            search: (prev: ProjectSearch) => ({ ...prev, add: undefined, service: successData(res).id, tab: 'releases' as const }),
          })
        },
        onError: form.fail,
      },
    )
  }

  return (
    <DockedPanel title="Add a service" onClose={close} className="lg:w-[min(36rem,50%)]">
      {project.deleting ? (
        <p className="px-4 py-3 text-sm">{project.name} is being deleted, so it can't take new services.</p>
      ) : (
        <form ref={formRef} onSubmit={submit} onInput={() => setSubmitted(false)} className="flex flex-col gap-6 px-4 py-4">
          <p className="text-sm text-pretty text-muted-foreground">
            It runs in {project.name}'s namespace on {project.environment.clusterName}, and Velrod deploys it as soon as
            it's added. Other settings, such as more variables, can change once it runs.
          </p>
          <FormErrors title="Couldn't add the service" errors={form.errors} />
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
                "What it's called in the project, which its address there comes from."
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
          <ImageField
            id="service-image"
            value={draft.image}
            onChange={(image) => setDraft((d) => ({ ...d, image }))}
            inspection={inspection}
            {...form.field('settings.image')}
          />
          <LoginFields id="service-login" open={loginOpen} onOpenChange={setLoginOpen} login={login} />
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
          <NewServiceVolume
            projectId={project.id}
            declared={declared}
            checked={withVolume}
            onChange={setVolumeChosen}
            field={form.field}
          />
          <RunFields
            id="service"
            draft={draft}
            single={withVolume}
            onChange={(change) => setDraft((d) => ({ ...d, ...change }))}
            errors={Object.fromEntries(Object.keys(settingsLabels).map((k) => [k, form.field(k).serverError]))}
            onEdit={clear}
          />
          <EnvField
            id="service-variables"
            value={env}
            onChange={setEnv}
            hint={
              <>
                Optional. One KEY=value a line, as in a .env file, which you can paste here. Velrod keeps them encrypted. A value
                can use another service's variable, as{' '}
                <span className="font-mono text-xs wrap-anywhere">{reference('DATABASE_URL', 'postgres')}</span>.
              </>
            }
            refers={{ projectId: project.id }}
            {...form.field('variables')}
          />
          {/* Secondary first, so the primary action sits at the end of the row, as in dialogs */}
          <div className="flex flex-wrap gap-2">
            <Button type="button" variant="outline" onClick={close}>
              Cancel
            </Button>
            {/* Not disabled while it's added, which would drop focus: a second submit waits instead */}
            <Button type="submit" aria-disabled={create.isPending || waiting} className="aria-disabled:opacity-50">
              {create.isPending ? 'Adding the service…' : waiting ? 'Reading the image…' : 'Add and deploy'}
            </Button>
          </div>
          <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
        </form>
      )}
    </DockedPanel>
  )
}
