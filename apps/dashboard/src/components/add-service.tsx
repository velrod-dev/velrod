import { useQueryClient } from '@tanstack/react-query'
import { useNavigate } from '@tanstack/react-router'
import { XIcon } from 'lucide-react'
import { useEffect, useRef, useState, type FormEvent, type KeyboardEvent } from 'react'
import { getListAllServicesQueryKey, getListServicesQueryKey, useCreateService, type Project, type RegistryLogin } from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { FormErrors, TextField } from '@/components/form-field'
import { EnvField, ImageField, LoginFields, PortsField, RunFields } from '@/components/service-fields'
import { Button } from '@/components/ui/button'
import { useApiForm } from '@/hooks/use-api-form'
import { useImageInspection, useLoginFold } from '@/hooks/use-image-inspection'
import { parseEnv } from '@/lib/env'
import { newDraft, portLabels, portRow, settingsLabels, settingsOf, type SettingsDraft } from '@/lib/service-draft'
import { hostnameFor, type ProjectSearch } from '@/lib/services'

/**
 * A new service of the project, from an image, deployed as soon as it's added: docked beside the canvas, where its card
 * lands. Close, or Esc outside a field, puts focus back on the canvas.
 */
export function AddServicePanel({ project }: { project: Project }) {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const create = useCreateService()
  const headingRef = useRef<HTMLHeadingElement>(null)
  // Opening moves focus to its heading, as a page would
  useEffect(() => headingRef.current?.focus(), [])
  const [name, setName] = useState('')
  const [draft, setDraft] = useState<SettingsDraft>(newDraft)
  const [login, setLogin] = useState<RegistryLogin>({ username: '', password: '' })
  const [env, setEnv] = useState('')
  const usedLogin = login.username && login.password ? login : undefined
  const inspection = useImageInspection(draft.image, usedLogin, project.environment.clusterId)
  // A registry that wants a login says so, so the login's fields open to take one
  const [loginOpen, setLoginOpen] = useLoginFold(inspection.problem?.kind === 'unauthorized')

  // Ports follow the last image read until someone changes them
  const [portsEdited, setPortsEdited] = useState(false)
  const [imagePorts, setImagePorts] = useState<{ digest?: string; ports: SettingsDraft['ports'] }>({ ports: [] })
  const details = inspection.details
  if (details && details.digest !== imagePorts.digest) {
    setImagePorts({ digest: details.digest, ports: details.ports.map((n) => portRow(String(n))) })
  }
  const ports = portsEdited ? draft.ports : imagePorts.ports
  const settings = { ...draft, ports }
  const form = useApiForm({ ...settingsLabels, ...portLabels(ports.length) })

  const close = () => {
    void navigate({ to: '/projects/$projectId', params: { projectId: project.id }, search: (prev: ProjectSearch) => ({ ...prev, add: undefined }) }).then(
      () => document.getElementById('services-heading')?.focus(),
    )
  }
  const onKeyDown = (e: KeyboardEvent) => {
    const target = e.target as Element
    if (e.key !== 'Escape' || e.defaultPrevented || target.closest('dialog, input, textarea, select')) return
    close()
  }

  const portErrors = Object.fromEntries(
    ports.map((_, i) => [`settings.ports[${i}].number`, form.field(`settings.ports[${i}].number`).serverError]),
  )
  const hostname = name.trim() ? hostnameFor(name) : ''
  const firstPort = ports[0]?.number
  // Every field's server error goes once the person edits it
  const clear = form.field('name').onEdit

  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    if (create.isPending) return
    form.start()
    create.mutate(
      {
        projectId: project.id,
        data: { name: name.trim(), settings: settingsOf(settings), login: usedLogin, variables: parseEnv(env).variables },
      },
      {
        onSuccess: (res) => {
          void queryClient.invalidateQueries({ queryKey: getListServicesQueryKey(project.id) })
          void queryClient.invalidateQueries({ queryKey: getListAllServicesQueryKey() })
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
    <aside
      aria-labelledby="add-service-heading"
      onKeyDown={onKeyDown}
      className="flex min-h-0 w-full flex-col overflow-y-auto overscroll-contain border-s bg-background lg:w-[min(36rem,50%)] lg:shrink-0"
    >
      <div className="sticky top-0 z-20 flex shrink-0 items-start gap-2 border-b bg-background px-4 pt-3 pb-2">
        <h2 id="add-service-heading" ref={headingRef} tabIndex={-1} className="min-w-0 flex-1 text-[0.9375rem] font-medium outline-none">
          Add a service
        </h2>
        <Button type="button" variant="ghost" size="icon-sm" onClick={close} className="-me-1.5 pointer-coarse:size-10">
          <XIcon aria-hidden="true" />
          <span className="sr-only">Close Add a service</span>
        </Button>
      </div>
      {project.deleting ? (
        <p className="px-4 py-3 text-sm">{project.name} is being deleted, so it can't take new services.</p>
      ) : (
    <form ref={form.formRef} onSubmit={submit} className="flex flex-col gap-6 px-4 py-4">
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
      <LoginFields id="service-login" open={loginOpen} onOpenChange={setLoginOpen} login={login} onChange={setLogin} />
      <PortsField
        ports={ports}
        onChange={(edited) => {
          setPortsEdited(true)
          setDraft((d) => ({ ...d, ports: edited }))
        }}
        errors={portErrors}
        onEdit={clear}
      />
      <RunFields
        id="service"
        draft={draft}
        onChange={(change) => setDraft((d) => ({ ...d, ...change }))}
        errors={Object.fromEntries(Object.keys(settingsLabels).map((k) => [k, form.field(k).serverError]))}
        onEdit={clear}
      />
      <EnvField
        id="service-variables"
        value={env}
        onChange={setEnv}
        hint="Optional. One KEY=value a line, as in a .env file, which you can paste here. Velrod keeps them encrypted."
      />
      {/* Secondary first, so the primary action sits at the end of the row, as in dialogs */}
      <div className="flex flex-wrap gap-2">
        <Button type="button" variant="outline" onClick={close}>
          Cancel
        </Button>
        {/* Not disabled while it's added, which would drop focus: a second submit waits instead */}
        <Button type="submit" aria-disabled={create.isPending} className="aria-disabled:opacity-50">
          {create.isPending ? 'Adding the service…' : 'Add and deploy'}
        </Button>
      </div>
      <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
    </form>
      )}
    </aside>
  )
}
