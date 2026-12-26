import { LoaderCircleIcon, PlusIcon, TriangleAlertIcon, XIcon } from 'lucide-react'
import { useId, useRef, type ChangeEvent, type FocusEvent, type ReactNode } from 'react'
import type { ImageDetails, ImageProblem } from '@/api/api.gen'
import { Fold } from '@/components/fold'
import { CheckboxField, TextAreaField, TextField } from '@/components/form-field'
import { Button } from '@/components/ui/button'
import { nameList } from '@/lib/format'
import { identifierInput } from '@/lib/forms'
import { parseEnv } from '@/lib/env'
import { cn } from '@/lib/utils'
import type { RegistryLoginInput, useImageInspection } from '@/hooks/use-image-inspection'
import { portFields, portRow, type SettingsDraft } from '@/lib/service-draft'

// Problems that mean the image as typed won't deploy, as opposed to a registry that's busy or out of reach for now
const blocking: ImageProblem['kind'][] = ['invalid', 'not-found', 'unauthorized']

type Inspection = ReturnType<typeof useImageInspection>

/**
 * The image to run, with what its registry says of it below, read as it's typed. A problem shows once the field's
 * been left, as other fields' errors do, and one that means it won't deploy holds the form back too.
 */
export function ImageField({
  id,
  value,
  onChange,
  inspection,
  serverError,
  onEdit,
}: {
  id: string
  value: string
  onChange: (image: string) => void
  inspection: Inspection
  serverError?: string
  onEdit?: (name: string) => void
}) {
  const { problem } = inspection
  return (
    <div className="flex flex-col gap-2">
      <TextField
        id={id}
        name="settings.image"
        label="Image"
        hint="As you'd pull it, such as nginx:1.29 or ghcr.io/acme/api:2.1. Velrod pins it to its digest as it deploys."
        maxLength={512}
        {...identifierInput}
        className="font-mono"
        placeholder="nginx:1.29"
        constraintMessage="Enter an image, such as nginx:1.29."
        // The registry's word holds the form back like a constraint, so a submit stops at it with the reason
        problem={problem && blocking.includes(problem.kind) ? problem.detail : undefined}
        serverError={serverError}
        onEdit={onEdit}
        value={value}
        onChange={(e) => onChange(e.currentTarget.value)}
      />
      <ImageReport {...inspection} />
    </div>
  )
}

// What the registry said of the image, said to a screen reader in brief as it changes
function ImageReport({ details, problem, reading, awaitsLogin }: Inspection) {
  let said = ''
  let shown: ReactNode = null
  if (awaitsLogin) {
    said = 'Velrod reads it once you leave the login.'
    shown = <p className="text-muted-foreground">{said}</p>
  } else if (reading) {
    said = 'Reading the image.'
    shown = (
      <p className="flex items-center gap-1.5 text-muted-foreground">
        <LoaderCircleIcon aria-hidden="true" className="size-4 shrink-0 motion-safe:animate-spin" />
        Reading the image from its registry…
      </p>
    )
  } else if (problem && !blocking.includes(problem.kind)) {
    // A registry that's busy or out of reach doesn't stop the deploy, which reads it again
    said = problem.detail
    shown = (
      <p className="flex items-start gap-1.5 text-muted-foreground">
        <TriangleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-warning" />
        {problem.detail}
      </p>
    )
  } else if (details) {
    said = `Read the image: ${imageFacts(details).join(' ')}`
    shown = <ImageFacts details={details} />
  }
  return (
    <div className="text-sm">
      {shown}
      <span aria-live="polite" className="sr-only">
        {said}
      </span>
    </div>
  )
}

// What a service of this image does, from its config, in sentences
function imageFacts(d: ImageDetails) {
  const facts = [
    d.ports.length > 0 ? `It listens on ${nameList(d.ports.map(String))}.` : 'Its config names no port.',
    d.root ? 'It runs as root, in a user namespace of its own where the nodes can give it one.' : `It runs as user ${d.user}.`,
  ]
  if (d.volumes.length > 0) {
    facts.push(`It keeps data in ${nameList(d.volumes)}, which outlives its replicas only in a volume.`)
  }
  return facts
}

function ImageFacts({ details: d }: { details: ImageDetails }) {
  const facts = imageFacts(d)
  const digest = d.digest.replace(/^(sha256:)(.{12}).*$/, '$1$2')
  return (
    <div className="flex flex-col gap-1 rounded-lg border px-3 py-2">
      <p className="min-w-0 wrap-anywhere">
        <span className="font-mono text-xs">
          {d.repository}
          {d.tag ? `:${d.tag}` : ''}
        </span>{' '}
        <span className="text-muted-foreground">
          at <span className="font-mono text-xs">{digest}</span>, built for {platformList(d.platforms)}
        </span>
      </p>
      <ul className="flex flex-col gap-0.5 text-muted-foreground">
        {facts.map((f) => (
          <li key={f} className={cn(f.includes('goes whenever') && 'text-foreground')}>
            {f}
          </li>
        ))}
      </ul>
    </div>
  )
}

// Platforms in brief: Linux's architectures named, the rest counted
function platformList(platforms: string[]) {
  const linux = platforms.filter((p) => p.startsWith('linux/')).map((p) => p.slice('linux/'.length))
  if (linux.length <= 3) return nameList(linux.length > 0 ? linux : platforms)
  return `${linux.slice(0, 2).join(', ')} and ${linux.length - 2} more`
}

/**
 * The ports the service listens on, each of which can also open on every node's address. Field names follow the
 * API's, so its errors land on the row they're about.
 */
export function PortsField({
  ports,
  onChange,
  errors,
  onEdit,
}: {
  ports: SettingsDraft['ports']
  onChange: (ports: SettingsDraft['ports']) => void
  errors: Record<string, string | undefined>
  onEdit?: (name: string) => void
}) {
  const id = useId()
  const addRef = useRef<HTMLButtonElement>(null)
  const change = (next: SettingsDraft['ports']) => {
    for (const field of portFields(ports.length)) onEdit?.(field)
    onChange(next)
  }
  const set = (key: number, changed: Partial<SettingsDraft['ports'][number]>) =>
    change(ports.map((p) => (p.key === key ? { ...p, ...changed } : p)))
  return (
    <fieldset aria-describedby={`${id}-hint`} className="flex flex-col gap-3">
      <legend className="mb-2 text-sm font-medium">Ports</legend>
      <p id={`${id}-hint`} className="text-sm text-muted-foreground">
        The project's other services reach it at its name and these ports. Velrod checks the first one to know it's
        ready. A service with none, such as a worker, is ready once it runs.
      </p>
      {ports.length > 0 ? (
        <ul className="flex flex-col gap-3">
          {ports.map((p, i) => (
            <li key={p.key} className="flex flex-col gap-2 rounded-lg border p-3">
              <div className="flex items-start gap-2">
                <div className="min-w-0 flex-1">
                  <TextField
                    id={`${id}-port-${p.key}`}
                    name={`settings.ports[${i}].number`}
                    label={`Port ${i + 1}`}
                    type="number"
                    inputMode="numeric"
                    min={1}
                    max={65535}
                    step={1}
                    className="w-32"
                    constraintMessage="Enter a port from 1 to 65535."
                    serverError={errors[`settings.ports[${i}].number`]}
                    value={p.number}
                    onChange={(e) => set(p.key, { number: e.currentTarget.value })}
                  />
                </div>
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-sm"
                  className="mt-6 text-muted-foreground pointer-coarse:size-10"
                  onClick={() => {
                    change(ports.filter((x) => x.key !== p.key))
                    // The row and its button go, so focus moves to what stays in its place
                    addRef.current?.focus()
                  }}
                >
                  <XIcon aria-hidden="true" />
                  <span className="sr-only">Remove port {p.number || i + 1}</span>
                </Button>
              </div>
              <CheckboxField
                id={`${id}-nodes-${p.key}`}
                name={`settings.ports[${i}].onNodes`}
                label={`Open ${p.number ? `port ${p.number}` : 'it'} on every node's address too`}
                hint="Kubernetes picks a port from 30000 to 32767 for it, the same on every node."
                checked={p.onNodes}
                onChange={(onNodes) => set(p.key, { onNodes })}
              />
            </li>
          ))}
        </ul>
      ) : null}
      <Button
        ref={addRef}
        type="button"
        variant="outline"
        className="self-start"
        onClick={() => change([...ports, portRow()])}
        disabled={ports.length >= 10}
      >
        <PlusIcon aria-hidden="true" />
        Add port
      </Button>
    </fieldset>
  )
}

/** How the service runs once its image is known: its health check, size and replicas. */
export function RunFields({
  id,
  draft,
  single = false,
  onChange,
  errors,
  onEdit,
}: {
  id: string
  draft: SettingsDraft
  // Whether it has a volume, which one replica at a time can use
  single?: boolean
  onChange: (change: Partial<SettingsDraft>) => void
  errors: Record<string, string | undefined>
  onEdit?: (name: string) => void
}) {
  const number = { type: 'number', inputMode: 'numeric', step: 1, className: 'w-40' } as const
  return (
    <>
      <TextField
        id={`${id}-health`}
        name="settings.health"
        label="Health check"
        hint="An HTTP path its first port answers with a 2xx or 3xx status, such as /healthz. Left empty, Velrod checks that the port takes connections."
        optional
        maxLength={256}
        pattern="/\S*"
        {...identifierInput}
        className="font-mono"
        placeholder="/healthz"
        constraintMessage="Enter a path starting with /, with no spaces."
        serverError={errors['settings.health']}
        onEdit={onEdit}
        value={draft.health}
        onChange={(e) => onChange({ health: e.currentTarget.value })}
      />
      {/* The three share their rows, label, hint, field and error, so the fields line up whatever their hints' lengths */}
      <div className="grid gap-6 sm:grid-cols-3 sm:grid-rows-[repeat(4,auto)] sm:gap-y-2 sm:*:row-span-4 sm:*:grid! sm:*:grid-rows-subgrid">
        <TextField
          id={`${id}-cpu`}
          name="settings.cpu"
          label="CPU, in millicores"
          hint="What it's given: 1000 is a core. It may use more while its node has some to spare."
          {...number}
          min={10}
          max={64000}
          constraintMessage="Enter from 10 to 64000 millicores."
          serverError={errors['settings.cpu']}
          onEdit={onEdit}
          value={draft.cpu}
          onChange={(e) => onChange({ cpu: e.currentTarget.value })}
        />
        <TextField
          id={`${id}-memory`}
          name="settings.memory"
          label="Memory, in MiB"
          hint="What it's given, and the most it may use: past it, it's stopped and started again."
          {...number}
          min={16}
          max={262144}
          constraintMessage="Enter from 16 to 262144 MiB."
          serverError={errors['settings.memory']}
          onEdit={onEdit}
          value={draft.memory}
          onChange={(e) => onChange({ memory: e.currentTarget.value })}
        />
        <TextField
          id={`${id}-replicas`}
          name="settings.replicas"
          label="Replicas"
          hint={single ? 'One at most, as one at a time can use its volume. 0 stops it.' : 'How many copies run, spread over the nodes. 0 stops it.'}
          {...number}
          min={0}
          max={single ? 1 : 20}
          constraintMessage={single ? 'Enter 0 or 1: one replica at a time can use its volume.' : 'Enter from 0 to 20 replicas.'}
          serverError={errors['settings.replicas']}
          onEdit={onEdit}
          value={draft.replicas}
          onChange={(e) => onChange({ replicas: e.currentTarget.value })}
        />
      </div>
      <TextAreaField
        id={`${id}-pre-deploy`}
        name="settings.preDeploy"
        label="Pre-deploy command"
        hint="Runs once on each deploy, before any new replica starts, with its image and variables, such as a database's migrations. If it fails, or runs past 15 minutes, the deploy stops and what runs stays as it is. Velrod runs it with /bin/sh."
        optional
        message={errors['settings.preDeploy']}
        rows={1}
        maxLength={4096}
        {...identifierInput}
        className="min-h-9 pointer-coarse:min-h-12"
        placeholder="npm run migrate"
        value={draft.preDeploy}
        onChange={(e) => {
          onChange({ preDeploy: e.currentTarget.value })
          onEdit?.('settings.preDeploy')
        }}
      />
    </>
  )
}

/**
 * The login to the image's registry, for a private image, folded away until it's needed: it opens itself when the
 * registry asks for one. The token is kept sealed, and the API never gives it out again.
 */
export function LoginFields({
  id,
  open,
  onOpenChange,
  login,
  saved,
}: {
  id: string
  open: boolean
  onOpenChange: (open: boolean) => void
  login: RegistryLoginInput
  // Whether the service has one already, which these fields replace
  saved?: boolean
}) {
  const { username, password } = login.typed
  const change = (name: 'username' | 'password') => (e: ChangeEvent<HTMLInputElement>) =>
    login.change({ ...login.typed, [name]: e.currentTarget.value }, (e.nativeEvent as InputEvent).inputType === 'insertFromPaste')
  // Focus leaves for neither the other field, the token's Show button nor another window, where it may be looked up
  const leave = (e: FocusEvent<HTMLDivElement>) => {
    const stays = [e.relatedTarget, document.activeElement].some((el) => e.currentTarget.contains(el))
    if (!stays) login.finish()
  }
  const summary = username ? (
    <span className="min-w-0 text-muted-foreground wrap-anywhere">as {username}</span>
  ) : saved ? (
    <span className="text-muted-foreground">saved</span>
  ) : (
    <span className="text-muted-foreground">for a private image</span>
  )
  return (
    <div className="-mx-4 rounded-lg">
      <Fold label="Registry login" summary={summary} open={open} onOpenChange={onOpenChange}>
        <div onBlur={leave} className="flex flex-col gap-4 pt-1">
          <p className="text-sm text-muted-foreground">
            {saved
              ? "Velrod has a login for the image's registry. A new one replaces it, and moving the image to another registry removes it."
              : 'A username, with a token that may read the image, such as a GitHub token with read:packages for ghcr.io.'}
          </p>
          <TextField
            id={`${id}-username`}
            name="login.username"
            label="Username"
            optional={!password}
            {...identifierInput}
            constraintMessage="Enter the username the token belongs to."
            value={username}
            onChange={change('username')}
          />
          <TextField
            id={`${id}-password`}
            name="login.password"
            label="Token"
            type="password"
            autoComplete="off"
            optional={!username}
            constraintMessage="Enter the token, or a password the registry takes."
            value={password}
            onChange={change('password')}
          />
        </div>
      </Fold>
    </div>
  )
}

/**
 * Variables as a .env file: one KEY=value a line, as you'd paste it. Lines it can't read show below it once it's
 * been left, and hold the form back.
 */
export function EnvField({
  id,
  value,
  onChange,
  hint,
  rows = 6,
  serverError,
}: {
  id: string
  value: string
  onChange: (text: string) => void
  hint: ReactNode
  rows?: number
  serverError?: string
}) {
  return (
    <TextAreaField
      id={id}
      name="variables"
      label="Variables"
      hint={hint}
      message={serverError ?? parseEnv(value).errors.join(' ')}
      rows={rows}
      {...identifierInput}
      className="min-h-24"
      placeholder={'DATABASE_URL=postgres://db:5432/shop\nLOG_LEVEL=info'}
      value={value}
      onChange={(e) => onChange(e.currentTarget.value)}
    />
  )
}
