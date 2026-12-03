import { useQueryClient } from '@tanstack/react-query'
import {
  createFileRoute,
  useCanGoBack,
  useNavigate,
  useRouter,
  type ErrorComponentProps,
} from '@tanstack/react-router'
import { CircleAlertIcon } from 'lucide-react'
import { useRef, useState, type ComponentProps, type FormEvent, type RefObject } from 'react'
import { flushSync } from 'react-dom'
import {
  getGetSSHKeySuspenseQueryOptions,
  getListMachinesQueryKey,
  useCreateMachine,
  useGetSSHKeySuspense,
} from '@/api/api.gen'
import { ApiError } from '@/api/fetch'
import { CopyButton } from '@/components/copy-button'
import { LoadError } from '@/components/load-error'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Field, FieldDescription, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { useFieldValidity } from '@/hooks/use-field-validity'
import { MAIN_CONTENT_ID } from '@/lib/landmarks'

// A dialog over the machines list; as a route, Back closes it and a reload keeps it open
export const Route = createFileRoute('/machines/new')({
  head: () => ({ meta: [{ title: 'Add machine | Velrod' }] }),
  // The key is created once when the API first starts, so it never goes stale
  loader: ({ context }) =>
    context.queryClient.query({ ...getGetSSHKeySuspenseQueryOptions(), staleTime: 'static' }),
  errorComponent: NewMachineError,
  component: NewMachineDialog,
})

const description =
  'Velrod reaches the machine over SSH. Nothing connects to it yet: checking the connection comes when you use it in a cluster.'

// Open while the route is; closing plays the exit animation, then leaves. Leaving steps back to the list, so Back
// there doesn't reopen the dialog; opened by a fresh load, the dialog replaces itself with the list instead.
function useRouteDialog() {
  const router = useRouter()
  const navigate = useNavigate()
  const canGoBack = useCanGoBack()
  const [open, setOpen] = useState(true)
  // Set before closing after a successful add, so the list can confirm it
  const added = useRef<string>(undefined)
  const [opener] = useState(() => document.activeElement)

  const leave = () => {
    const name = added.current
    if (name !== undefined) void navigate({ to: '/machines', search: { added: name }, replace: true, resetScroll: false })
    else if (canGoBack) router.history.back()
    else void navigate({ to: '/machines', replace: true, resetScroll: false })
  }

  return {
    rootProps: {
      open,
      onOpenChange: setOpen,
      onOpenChangeComplete: (isOpen: boolean) => {
        if (!isOpen) leave()
      },
      // A stray click outside must not throw away what was typed; Esc, Cancel and Close still close it
      disablePointerDismissal: true,
    },
    contentProps: {
      // Back to what opened the dialog; if that is gone (the first machine replaces the empty state) or the dialog
      // opened with the page, to the page title, so focus doesn't fall to the top of the document
      finalFocus: () =>
        opener instanceof HTMLElement && opener !== document.body && opener.isConnected
          ? opener
          : document.getElementById(MAIN_CONTENT_ID),
    },
    closeAfterAdding: (name?: string) => {
      added.current = name
      setOpen(false)
    },
  }
}

// The dialog over the list, laid out so the fields scroll between a fixed header and an always visible footer
const contentClass = 'max-h-[calc(100dvh-2rem)] gap-0 overflow-y-auto overscroll-contain p-0 sm:max-w-xl'

function NewMachineDialog() {
  const { rootProps, contentProps, closeAfterAdding } = useRouteDialog()
  const nameRef = useRef<HTMLInputElement>(null)

  return (
    <Dialog {...rootProps}>
      <DialogContent {...contentProps} initialFocus={nameRef} className={contentClass}>
        <DialogHeader className="px-5 pt-5 pe-12">
          <DialogTitle>Add machine</DialogTitle>
          <DialogDescription>{description}</DialogDescription>
        </DialogHeader>
        <AddMachineForm nameRef={nameRef} onAdded={closeAfterAdding} />
      </DialogContent>
    </Dialog>
  )
}

function NewMachineError({ error }: ErrorComponentProps) {
  const { rootProps, contentProps } = useRouteDialog()
  return (
    <Dialog {...rootProps}>
      <DialogContent {...contentProps} className="sm:max-w-xl">
        <DialogHeader className="pe-8">
          <DialogTitle>Add machine</DialogTitle>
        </DialogHeader>
        <LoadError title="Couldn't load Velrod's SSH key." error={error} />
      </DialogContent>
    </Dialog>
  )
}

type FieldName = 'name' | 'address' | 'sshPort' | 'sshUser'

const labels: Record<FieldName, string> = {
  name: 'Name',
  address: 'Address',
  sshPort: 'SSH port',
  sshUser: 'SSH user',
}

const isFieldName = (field: string): field is FieldName => field in labels

// Identifiers, not prose: no autocorrect, capitalization or spellcheck
const identifierInput = {
  autoComplete: 'off',
  autoCapitalize: 'none',
  autoCorrect: 'off',
  spellCheck: false,
} as const

// Its own component so its effects run once the dialog's portal has mounted the form
function AddMachineForm({
  nameRef,
  onAdded,
}: {
  nameRef: RefObject<HTMLInputElement | null>
  onAdded: (name?: string) => void
}) {
  const queryClient = useQueryClient()
  const createMachine = useCreateMachine()
  const formRef = useRef<HTMLFormElement>(null)
  const announcerRef = useRef<HTMLDivElement>(null)
  useFieldValidity(formRef, announcerRef)

  const [serverErrors, setServerErrors] = useState<Partial<Record<FieldName, string>>>({})
  const [formError, setFormError] = useState<string>()

  const clearServerError = (field: FieldName) =>
    setServerErrors((current) => {
      if (!(field in current)) return current
      const next = { ...current }
      delete next[field]
      return next
    })

  const onSubmit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    const form = e.currentTarget
    const values = new FormData(form)
    setFormError(undefined)

    createMachine.mutate(
      {
        data: {
          name: String(values.get('name')),
          address: String(values.get('address')),
          sshPort: Number(values.get('sshPort')),
          sshUser: String(values.get('sshUser')),
        },
      },
      {
        onSuccess: async (res) => {
          await queryClient.invalidateQueries({ queryKey: getListMachinesQueryKey() })
          onAdded(res.status === 201 ? res.data.name : undefined)
        },
        onError: (err) => {
          const fieldErrors = (err instanceof ApiError ? err.problem?.errors : undefined) ?? []
          const messages: Partial<Record<FieldName, string>> = {}
          for (const { field, message } of fieldErrors) {
            if (isFieldName(field)) messages[field] = `${labels[field]} ${message}.`
          }
          if (Object.keys(messages).length === 0) {
            setFormError(err.message)
            return
          }

          // Render the messages first, so they are in place when focus reaches the field
          flushSync(() => setServerErrors(messages))
          for (const [field, message] of Object.entries(messages)) {
            const input = form.elements.namedItem(field)
            if (input instanceof HTMLInputElement) input.setCustomValidity(message)
          }
          // Shows the errors like any other invalid input and moves focus to the first one
          form.reportValidity()
        },
      },
    )
  }

  return (
    <>
      <form ref={formRef} method="post" onSubmit={onSubmit} className="flex flex-col gap-6 pt-5">
        <div className="flex flex-col gap-6 px-5">
          <SSHKeySection />
          <p className="text-sm text-muted-foreground">All fields are required.</p>
          <FieldGroup>
            <FormField
              ref={nameRef}
              name="name"
              hint="Lowercase letters, digits and hyphens, like control-plane-1."
              constraintMessage="Use 1 to 63 lowercase letters, digits or hyphens, starting and ending with a letter or digit."
              serverError={serverErrors.name}
              onEdit={clearServerError}
              maxLength={63}
              pattern="[a-z0-9]([a-z0-9\-]*[a-z0-9])?"
              enterKeyHint="next"
              {...identifierInput}
            />
            <FormField
              name="address"
              hint="The host name or IP address Velrod connects to, without a port."
              constraintMessage="Enter a host name or an IP address."
              serverError={serverErrors.address}
              onEdit={clearServerError}
              maxLength={253}
              enterKeyHint="next"
              {...identifierInput}
            />
            <FormField
              name="sshPort"
              hint="The port the SSH server listens on, usually 22."
              constraintMessage="Enter a port number from 1 to 65535."
              serverError={serverErrors.sshPort}
              onEdit={clearServerError}
              defaultValue="22"
              inputMode="numeric"
              maxLength={5}
              pattern="([1-9][0-9]{0,3}|[1-5][0-9]{4}|6[0-4][0-9]{3}|65[0-4][0-9]{2}|655[0-2][0-9]|6553[0-5])"
              enterKeyHint="next"
              {...identifierInput}
            />
            <FormField
              name="sshUser"
              hint="The Linux user Velrod logs in as. It must be root or have passwordless sudo."
              constraintMessage="Enter a Linux user name: lowercase letters, digits, underscores or hyphens, starting with a letter or an underscore."
              serverError={serverErrors.sshUser}
              onEdit={clearServerError}
              maxLength={32}
              pattern="[a-z_][a-z0-9_\-]{0,31}"
              enterKeyHint="done"
              {...identifierInput}
            />
          </FieldGroup>

          {formError ? (
            <div role="alert" className="flex items-start gap-2 rounded-lg border border-destructive/40 p-3 text-sm">
              <CircleAlertIcon role="img" aria-label="Error" className="mt-0.5 size-4 shrink-0 text-destructive" />
              <div className="flex flex-col gap-1">
                <p className="font-medium">Couldn't add the machine.</p>
                <p className="text-muted-foreground">Details: {formError}</p>
              </div>
            </div>
          ) : null}
        </div>

        {/* Opaque and sticky, so it stays in view while the fields scroll under it */}
        <DialogFooter className="sticky bottom-0 m-0 bg-popover px-5 py-3">
          <DialogClose render={<Button type="button" variant="outline" />}>Cancel</DialogClose>
          {/* Disabled only while a valid submission is in flight, to prevent double posts */}
          <Button type="submit" disabled={createMachine.isPending}>
            {createMachine.isPending ? 'Adding machine…' : 'Add machine'}
          </Button>
        </DialogFooter>
      </form>

      {/* Inside the dialog, since the page behind it is inert. Announces errors that appear when the user leaves a field */}
      <div ref={announcerRef} aria-live="polite" className="sr-only" />
    </>
  )
}

// Single-quotes a value for POSIX shells, so the command stays safe whatever the key holds
const shellQuote = (value: string) => `'${value.replaceAll("'", `'\\''`)}'`

const authorizeCommand = (publicKey: string) =>
  `mkdir -p ~/.ssh && chmod 700 ~/.ssh && echo ${shellQuote(publicKey)} >> ~/.ssh/authorized_keys && chmod 600 ~/.ssh/authorized_keys`

function SSHKeySection() {
  const { data: key } = useGetSSHKeySuspense({ query: { select: (res) => res.data } })
  const command = authorizeCommand(key.publicKey)

  return (
    <section aria-labelledby="ssh-key-heading" className="flex flex-col gap-3 rounded-lg border p-4">
      <div className="flex flex-col gap-1">
        <h3 id="ssh-key-heading" className="text-sm font-medium">
          Authorize Velrod's SSH key
        </h3>
        <p className="text-sm text-muted-foreground">
          Velrod logs in with its own key. On the machine, run this as the SSH user you enter below:
        </p>
      </div>
      <CodeBlock text={command} copyLabel="Copy command" />
      {/* The command is what most people need, so the raw key waits behind a disclosure */}
      <details className="text-sm">
        <summary className="w-fit cursor-pointer rounded-sm text-muted-foreground outline-ring/50 hover:text-foreground focus-visible:outline-3">
          Public key and fingerprint
        </summary>
        <div className="mt-3 flex flex-col gap-2">
          <CodeBlock text={key.publicKey} copyLabel="Copy key" />
          <p className="text-muted-foreground">
            Fingerprint <code className="font-mono wrap-anywhere text-foreground">{key.fingerprint}</code>
          </p>
        </div>
      </details>
    </section>
  )
}

// Wraps anywhere instead of scrolling, so the whole key and command stay visible
function CodeBlock({ text, copyLabel }: { text: string; copyLabel: string }) {
  return (
    <div className="flex flex-col items-start gap-2">
      <pre className="w-full rounded-md bg-muted px-3 py-2 font-mono text-[0.8125rem] whitespace-pre-wrap wrap-anywhere">
        <code>{text}</code>
      </pre>
      <CopyButton text={text}>{copyLabel}</CopyButton>
    </div>
  )
}

type FormFieldProps = {
  name: FieldName
  hint: string
  // Shown when the browser's own constraints fail
  constraintMessage: string
  // Set when the server rejected the submitted value
  serverError?: string
  onEdit: (field: FieldName) => void
} & Omit<ComponentProps<typeof Input>, 'name' | 'id'>

function FormField({ name, hint, constraintMessage, serverError, onEdit, ...inputProps }: FormFieldProps) {
  const id = `machine-${name}`
  const message = serverError ?? constraintMessage
  return (
    <Field>
      <FieldLabel htmlFor={id}>{labels[name]}</FieldLabel>
      {/* Hints sit above the input so autofill popups and on-screen keyboards don't cover them */}
      <FieldDescription id={`${id}-hint`}>{hint}</FieldDescription>
      <Input
        {...inputProps}
        id={id}
        name={name}
        required
        aria-describedby={`${id}-hint`}
        data-error={`${id}-error`}
        className="peer h-9 pointer-coarse:h-12"
        onInput={() => onEdit(name)}
        onInvalid={(e) => {
          // Give the browser's own bubble the same clear message as the inline error
          if (!e.currentTarget.validity.customError) e.currentTarget.setCustomValidity(message)
        }}
      />
      {/* Always in the page so :user-invalid can reveal it; the hook links it to the input while shown */}
      <p id={`${id}-error`} className="hidden items-start gap-1.5 text-sm text-destructive peer-user-invalid:flex">
        <CircleAlertIcon role="img" aria-label="Error" className="mt-0.5 size-4 shrink-0" />
        <span>{message}</span>
      </p>
    </Field>
  )
}
