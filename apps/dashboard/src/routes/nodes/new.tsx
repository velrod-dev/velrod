import { useQueryClient } from '@tanstack/react-query'
import {
  Link,
  createFileRoute,
  useCanGoBack,
  useNavigate,
  useRouter,
  type ErrorComponentProps,
} from '@tanstack/react-router'
import { useRef, useState, type FormEvent, type RefObject } from 'react'
import {
  getGetSSHKeySuspenseQueryOptions,
  getListClustersSuspenseQueryOptions,
  getListNodesQueryKey,
  useCreateNode,
  useListClustersSuspense,
  type Cluster,
} from '@/api/api.gen'
import { FieldErrorText, FormErrors } from '@/components/form-field'
import { LoadError } from '@/components/load-error'
import { NodeFields } from '@/components/node-fields'
import { SSHKeySection } from '@/components/ssh-key-section'
import { Button, buttonVariants } from '@/components/ui/button'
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
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { useFieldValidity } from '@/hooks/use-field-validity'
import { useServerErrors } from '@/hooks/use-server-errors'
import { nodeFieldLabels } from '@/lib/forms'
import { MAIN_CONTENT_ID } from '@/lib/landmarks'

// A dialog over the nodes list; as a route, Back closes it and a reload keeps it open
export const Route = createFileRoute('/nodes/new')({
  head: () => ({ meta: [{ title: 'Add node | Velrod' }] }),
  // The key is created once when the API first starts, so it never goes stale
  loader: ({ context }) =>
    Promise.all([
      context.queryClient.query({ ...getGetSSHKeySuspenseQueryOptions(), staleTime: 'static' }),
      context.queryClient.query({ ...getListClustersSuspenseQueryOptions(), staleTime: 'static' }),
    ]),
  errorComponent: NewNodeError,
  component: NewNodeDialog,
})

const description =
  'The node joins the cluster you choose as a worker. Velrod reaches it over SSH; nothing connects to it yet.'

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
    if (name !== undefined) void navigate({ to: '/nodes', search: { added: name }, replace: true, resetScroll: false })
    else if (canGoBack) router.history.back()
    else void navigate({ to: '/nodes', replace: true, resetScroll: false })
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
      // Back to what opened the dialog; if that is gone (the first node replaces the empty state) or the dialog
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

function NewNodeDialog() {
  const { rootProps, contentProps, closeAfterAdding } = useRouteDialog()
  const { data: clusters } = useListClustersSuspense({ query: { select: (res) => res.data.items } })
  const clusterRef = useRef<HTMLSelectElement>(null)

  // A node always joins an existing cluster, so without one there is nothing to fill in yet
  if (clusters.length === 0) {
    return (
      <Dialog {...rootProps}>
        <DialogContent {...contentProps} className="sm:max-w-md">
          <DialogHeader className="pe-8">
            <DialogTitle>Add node</DialogTitle>
            <DialogDescription>
              Nodes join an existing cluster as workers, and there are no clusters yet. Create one first; you
              can add its workers there too.
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <DialogClose render={<Button type="button" variant="outline" />}>Cancel</DialogClose>
            <Link to="/clusters/new" className={buttonVariants()}>
              Create cluster
            </Link>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    )
  }

  return (
    <Dialog {...rootProps}>
      <DialogContent {...contentProps} initialFocus={clusterRef} className={contentClass}>
        <DialogHeader className="px-5 pt-5 pe-12">
          <DialogTitle>Add node</DialogTitle>
          <DialogDescription>{description}</DialogDescription>
        </DialogHeader>
        <AddNodeForm clusters={clusters} clusterRef={clusterRef} onAdded={closeAfterAdding} />
      </DialogContent>
    </Dialog>
  )
}

function NewNodeError({ error }: ErrorComponentProps) {
  const { rootProps, contentProps } = useRouteDialog()
  return (
    <Dialog {...rootProps}>
      <DialogContent {...contentProps} className="sm:max-w-xl">
        <DialogHeader className="pe-8">
          <DialogTitle>Add node</DialogTitle>
        </DialogHeader>
        <LoadError title="Couldn't load the clusters or Velrod's SSH key." error={error} />
      </DialogContent>
    </Dialog>
  )
}

// Each message from the API continues its field's name
const labels: Record<string, string> = { clusterId: 'Cluster', ...nodeFieldLabels() }

// Its own component so its effects run once the dialog's portal has mounted the form
function AddNodeForm({
  clusters,
  clusterRef,
  onAdded,
}: {
  clusters: Cluster[]
  clusterRef: RefObject<HTMLSelectElement | null>
  onAdded: (name?: string) => void
}) {
  const queryClient = useQueryClient()
  const createNode = useCreateNode()
  const formRef = useRef<HTMLFormElement>(null)
  const announcerRef = useRef<HTMLDivElement>(null)
  useFieldValidity(formRef, announcerRef)
  const serverErrors = useServerErrors(labels)
  const [formErrors, setFormErrors] = useState<string[]>([])

  const onSubmit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    const form = e.currentTarget
    const values = new FormData(form)
    setFormErrors([])

    createNode.mutate(
      {
        data: {
          clusterId: String(values.get('clusterId')),
          name: String(values.get('name')),
          address: String(values.get('address')),
          sshPort: Number(values.get('sshPort')),
          sshUser: String(values.get('sshUser')),
        },
      },
      {
        onSuccess: async (res) => {
          await queryClient.invalidateQueries({ queryKey: getListNodesQueryKey() })
          onAdded(res.status === 201 ? res.data.name : undefined)
        },
        onError: (err) => setFormErrors(serverErrors.show(form, err)),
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
            <ClusterField
              ref={clusterRef}
              clusters={clusters}
              serverError={serverErrors.errors.clusterId}
              onEdit={serverErrors.clear}
            />
            <NodeFields
              idPrefix="node"
              nameHint="Its Kubernetes node name: lowercase letters, digits and hyphens, like worker-1."
              errors={serverErrors.errors}
              onEdit={serverErrors.clear}
            />
          </FieldGroup>

          <FormErrors title="Couldn't add the node." errors={formErrors} />
        </div>

        {/* Opaque and sticky, so it stays in view while the fields scroll under it */}
        <DialogFooter className="sticky bottom-0 m-0 bg-popover px-5 py-3">
          <DialogClose render={<Button type="button" variant="outline" />}>Cancel</DialogClose>
          {/* Disabled only while a valid submission is in flight, to prevent double posts */}
          <Button type="submit" disabled={createNode.isPending}>
            {createNode.isPending ? 'Adding node…' : 'Add node'}
          </Button>
        </DialogFooter>
      </form>

      {/* Inside the dialog, since the page behind it is inert. Announces errors that appear when the user leaves a field */}
      <div ref={announcerRef} aria-live="polite" className="sr-only" />
    </>
  )
}

// A native select, so it takes part in the form's own validation like the inputs do
function ClusterField({
  ref,
  clusters,
  serverError,
  onEdit,
}: {
  ref: RefObject<HTMLSelectElement | null>
  clusters: Cluster[]
  serverError?: string
  onEdit: (name: string) => void
}) {
  const id = 'node-clusterId'
  const message = serverError ?? 'Choose the cluster the node joins.'
  return (
    <Field>
      <FieldLabel htmlFor={id}>{labels.clusterId}</FieldLabel>
      <FieldDescription id={`${id}-hint`}>The cluster the node joins as a worker.</FieldDescription>
      <NativeSelect
        ref={ref}
        id={id}
        name="clusterId"
        required
        // With one cluster there is nothing to choose
        defaultValue={clusters.length === 1 ? clusters[0].id : ''}
        aria-describedby={`${id}-hint`}
        data-error={`${id}-error`}
        className="peer w-full [&>select]:h-9 pointer-coarse:[&>select]:h-12"
        onInput={() => onEdit('clusterId')}
        onInvalid={(e) => {
          if (!e.currentTarget.validity.customError) e.currentTarget.setCustomValidity(message)
        }}
      >
        <NativeSelectOption value="">Choose a cluster</NativeSelectOption>
        {clusters.map((c) => (
          <NativeSelectOption key={c.id} value={c.id}>
            {c.name}
          </NativeSelectOption>
        ))}
      </NativeSelect>
      {/* The select sits in a wrapper, so the wrapper is the peer that reveals this */}
      <FieldErrorText id={`${id}-error`} className="peer-has-[select:user-invalid]:flex">
        {message}
      </FieldErrorText>
    </Field>
  )
}
