import { useQueryClient } from '@tanstack/react-query'
import { Link, createFileRoute, notFound, useNavigate } from '@tanstack/react-router'
import { useState, type FormEvent } from 'react'
import { getListAllServicesQueryKey, getListServicesQueryKey, useCreateService, type RegistryLogin } from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'
import { FormErrors, TextField } from '@/components/form-field'
import { LoadError } from '@/components/load-error'
import { EnvField, ImageField, LoginFields, PortsField, RunFields } from '@/components/service-fields'
import { Button, buttonVariants } from '@/components/ui/button'
import { useApiForm } from '@/hooks/use-api-form'
import { useImageInspection, useLoginFold } from '@/hooks/use-image-inspection'
import { parseEnv } from '@/lib/env'
import { projectQuery } from '@/lib/projects'
import { newDraft, portLabels, portRow, settingsLabels, settingsOf, type SettingsDraft } from '@/lib/service-draft'
import { hostnameFor } from '@/lib/services'
import { requirePermission } from '@/lib/session'

// A new service of the project, from an image, deployed as soon as it's added
export const Route = createFileRoute('/_signed-in/projects/$projectId_/services/new')({
  beforeLoad: ({ context }) => requirePermission(context.permissions, 'deploy', '/projects'),
  loader: async ({ context: { queryClient }, params: { projectId } }) => {
    const project = await queryClient.query(projectQuery(projectId)).catch((err: unknown) => {
      if (err instanceof ApiError && err.status === 404) throw notFound()
      throw err
    })
    return { title: `Add a service to ${project.name}`, project }
  },
  head: ({ loaderData }) => ({ meta: [{ title: `${loaderData?.title ?? 'Add a service'} | Velrod` }] }),
  errorComponent: ({ error }) => <LoadError title="Couldn't load the project." error={error} />,
  component: AddServicePage,
})

function AddServicePage() {
  const { project } = Route.useLoaderData()
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const create = useCreateService()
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

  if (project.deleting) {
    return <p className="text-sm">{project.name} is being deleted, so it can't take new services.</p>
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
            search: { service: successData(res).id, tab: 'releases' },
          })
        },
        onError: form.fail,
      },
    )
  }

  return (
    <form ref={form.formRef} onSubmit={submit} className="flex max-w-2xl flex-col gap-6">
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
        <Link to="/projects/$projectId" params={{ projectId: project.id }} className={buttonVariants({ variant: 'outline' })}>
          Cancel
        </Link>
        {/* Not disabled while it's added, which would drop focus: a second submit waits instead */}
        <Button type="submit" aria-disabled={create.isPending} className="aria-disabled:opacity-50">
          {create.isPending ? 'Adding the service…' : 'Add and deploy'}
        </Button>
      </div>
      <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
    </form>
  )
}
