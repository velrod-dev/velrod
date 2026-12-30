import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { useId, useRef, useState, type ReactNode } from 'react'
import { useSetVariables, type DatabaseConnection, type Project, type Service, type ServiceDatabase } from '@/api/api.gen'
import { Announcement } from '@/components/announcement'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { CopyButton } from '@/components/copy-button'
import { FormErrors, TextField } from '@/components/form-field'
import { Notice } from '@/components/notice'
import { Button } from '@/components/ui/button'
import { NativeSelectOption } from '@/components/ui/native-select'
import { Picker } from '@/components/volume-fields'
import { useAllowed } from '@/hooks/use-allowed'
import { useApiForm } from '@/hooks/use-api-form'
import { useRefreshServices } from '@/hooks/use-refresh-services'
import { downloadText } from '@/lib/logs'
import { identifierInput } from '@/lib/forms'
import { servicesQuery } from '@/lib/services'
import { settingsSections } from '@/lib/service-draft'
import { textLink } from '@/lib/styles'
import { connectionQuery } from '@/lib/templates'
import { reference, variablesQuery } from '@/lib/variables'

/** How to connect to a database: from the project's services, by a reference to its URL, or with its details, once they're asked for. */
export function ServiceConnect({ project, service: s, database }: { project: Project; service: Service; database: ServiceDatabase }) {
  const canDeploy = useAllowed('deploy') && !s.deleting && !project.deleting
  const refresh = useRefreshServices(project.id)
  const [notice, setNotice] = useState('')
  const [shown, setShown] = useState(false)
  const connection = useQuery({ ...connectionQuery(s), enabled: shown })
  const { data: services = [] } = useQuery(servicesQuery(project.id))
  const others = services.filter((o) => o.id !== s.id && !o.deleting && !o.database)
  const id = useId()
  return (
    <section aria-labelledby={`${id}-heading`} className="flex flex-col gap-3 rounded-lg border p-4">
      <div className="flex flex-col gap-1">
        <h3 id={`${id}-heading`} className="text-sm font-medium">
          Connect
        </h3>
        <p className="text-sm text-pretty text-muted-foreground">
          Other services use <span className="font-mono text-xs wrap-anywhere text-foreground">{reference(database.urlVariable, s.hostname)}</span>.
        </p>
      </div>
      <Notice message={notice} />
      {canDeploy ? (
        <div className="flex flex-wrap gap-2">
          {others.length > 0 ? (
            <UseInService
              service={s}
              database={database}
              others={others}
              onDone={(name, variable) => {
                refresh()
                setNotice(`${name} gets ${variable} once you deploy the changes.`)
              }}
            />
          ) : null}
          <Button type="button" size="sm" variant="outline" onClick={() => setShown((v) => !v)}>
            {shown ? 'Hide details' : 'Show details'}
          </Button>
        </div>
      ) : null}
      <Announcement message={!shown ? '' : connection.data ? 'Showing how to connect.' : connection.isError ? '' : 'Reading how to connect.'} />
      {!shown ? null : connection.data ? (
        <Details project={project} service={s} database={database} connection={connection.data} />
      ) : connection.isError ? (
        <FormErrors title="Couldn't read how to connect" errors={[connection.error.message]} />
      ) : (
        <p className="text-sm text-muted-foreground">Reading…</p>
      )}
    </section>
  )
}

function Details({ project, service: s, database, connection: c }: { project: Project; service: Service; database: ServiceDatabase; connection: DatabaseConnection }) {
  const { authority } = c
  return (
    <div className="flex flex-col gap-4">
      <dl className="flex flex-col gap-3 text-sm">
        <Detail term="URL in the project" value={c.url} />
        <Detail term="User" value={c.user} />
        <Detail term="Password" value={c.password} />
        {c.name ? <Detail term="Database name" value={c.name} /> : null}
        {c.outside?.[0] ? (
          <Detail term="URL from outside, encrypted" value={c.outside[0]} hint={c.outside.length > 1 ? "Any node's address works." : undefined} />
        ) : null}
      </dl>
      {c.outside ? null : (
        <p className="text-sm text-pretty text-muted-foreground">
          To connect from outside,{' '}
          <Link
            to="/projects/$projectId"
            params={{ projectId: project.id }}
            search={(prev) => ({ ...prev, tab: 'settings' as const })}
            hash={settingsSections.network.id}
            className={textLink(true)}
          >
            open port {database.securePort} in Settings
          </Link>
          .
        </p>
      )}
      {authority ? (
        <div className="flex flex-col items-start gap-2">
          <p className="text-sm text-pretty text-muted-foreground">To check that you reached {s.name} and nothing else, have your client trust this certificate.</p>
          <Button type="button" size="sm" variant="outline" onClick={() => downloadText(`${project.name}-authority.pem`, authority)}>
            Download certificate
          </Button>
        </div>
      ) : null}
    </div>
  )
}

function Detail({ term, value, hint }: { term: string; value: string; hint?: ReactNode }) {
  return (
    <div className="flex flex-col gap-0.5">
      <dt className="text-muted-foreground">{term}</dt>
      <dd className="flex min-w-0 items-start gap-2">
        <span className="min-w-0 self-center font-mono text-xs wrap-anywhere">{value}</span>
        <CopyButton text={value} label={`Copy ${term.replace(/^[A-Z](?=[a-z])/, (c) => c.toLowerCase())}`} className="shrink-0" />
      </dd>
      {hint ? <dd className="text-muted-foreground">{hint}</dd> : null}
    </div>
  )
}

// Gives another service a variable that refers to the database's URL, in place of any it has of that name
function UseInService({
  service: s,
  database,
  others,
  onDone,
}: {
  service: Service
  database: ServiceDatabase
  others: Service[]
  onDone: (name: string, variable: string) => void
}) {
  const save = useSetVariables()
  const form = useApiForm({ service: 'The service', name: 'The variable' })
  const id = useId()
  const [chosen, setChosen] = useState<string>()
  const [name, setName] = useState(database.urlVariable)
  const target = others.find((o) => o.id === chosen) ?? others[0]
  // What it has already, which stays as it is
  const variables = useQuery(variablesQuery(target.id))
  const replaced = variables.data?.some((v) => v.key === name.trim())
  const given = useRef({ name: '', variable: '' })
  return (
    <ConfirmDialog
      label="Use in a service…"
      title={`Use ${s.name} in a service`}
      intro="Adds its URL as a variable, which follows it if it changes."
      confirm="Add variable"
      pendingLabel="Adding…"
      errorTitle="It wasn't added."
      formId={`${id}-form`}
      onOpen={() => {
        form.reset()
        setChosen(undefined)
        setName(database.urlVariable)
      }}
      onConfirm={() =>
        form.submit(async () => {
          const key = name.trim()
          // Read again, as saving takes away whatever isn't listed
          const { data: has = [] } = await variables.refetch({ throwOnError: true })
          const items = [...has.filter((v) => v.key !== key).map((v) => ({ key: v.key })), { key, value: reference(database.urlVariable, s.hostname) }]
          given.current = { name: target.name, variable: key }
          return save.mutateAsync({ serviceId: target.id, data: { items } })
        })
      }
      onDone={() => onDone(given.current.name, given.current.variable)}
    >
      <form id={`${id}-form`} ref={form.formRef} aria-label={`Use ${s.name} in a service`} onSubmit={(e) => e.preventDefault()} className="flex flex-col gap-5">
        <Picker id={`${id}-service`} name="service" label="Service" hint="Gets the variable with its next deploy." value={target.id} onValue={setChosen} {...form.field('service')}>
          {others.map((o) => (
            <NativeSelectOption key={o.id} value={o.id}>
              {o.name}
            </NativeSelectOption>
          ))}
        </Picker>
        <TextField
          id={`${id}-name`}
          name="name"
          label="Variable"
          hint={replaced ? `Replaces the ${name.trim()} that ${target.name} has.` : 'The name the service reads it by.'}
          maxLength={256}
          pattern="[A-Za-z_][A-Za-z0-9_]*"
          {...identifierInput}
          className="font-mono"
          constraintMessage="Enter letters, digits and underscores, not starting with a digit."
          value={name}
          onChange={(e) => setName(e.currentTarget.value)}
          {...form.field('name')}
        />
        <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
      </form>
    </ConfirmDialog>
  )
}
