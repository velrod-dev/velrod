import { useQueryClient } from '@tanstack/react-query'
import { Link, createFileRoute, useNavigate } from '@tanstack/react-router'
import { useState, type FormEvent } from 'react'
import { getListClustersSuspenseQueryOptions, getListProjectsQueryKey, useCreateProject, useListClustersSuspense } from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { ClusterField } from '@/components/cluster-field'
import { FormErrors, TextField } from '@/components/form-field'
import { LoadError } from '@/components/load-error'
import { Button, buttonVariants } from '@/components/ui/button'
import { useApiForm } from '@/hooks/use-api-form'
import { namespaceFor } from '@/lib/projects'
import { requirePermission } from '@/lib/session'

export const Route = createFileRoute('/_signed-in/projects/new')({
  beforeLoad: ({ context }) => requirePermission(context.permissions, 'deploy', '/projects'),
  staticData: { title: 'New project' },
  head: () => ({ meta: [{ title: 'New project | Velrod' }] }),
  loader: ({ context }) => context.queryClient.query({ ...getListClustersSuspenseQueryOptions(), staleTime: 'static' }),
  errorComponent: ({ error }) => <LoadError title="Couldn't load the clusters." error={error} />,
  component: NewProjectPage,
})

// What each field's server message continues, as in "Name is already used by another project"
const labels = { name: 'Name', description: 'Description', clusterId: 'Cluster', namespace: 'Namespace' }

function NewProjectPage() {
  const { data: clusters } = useListClustersSuspense({
    query: { select: (res) => successData(res).items.filter((c) => c.setUp && !c.deleting) },
  })
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const create = useCreateProject()
  const form = useApiForm(labels)
  const [name, setName] = useState('')
  // The namespace follows the name until someone types one of their own
  const [namespace, setNamespace] = useState<string>()

  if (clusters.length === 0) {
    return (
      <div className="flex max-w-lg flex-col gap-4 text-sm">
        <p>A project runs on a cluster that's set up, and none is yet.</p>
        <Link to="/clusters" className={buttonVariants({ variant: 'outline', className: 'self-start' })}>
          Go to Clusters
        </Link>
      </div>
    )
  }

  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    if (create.isPending) return
    form.start()
    const values = new FormData(e.currentTarget)
    const text = (field: string) => String(values.get(field) ?? '').trim()
    create.mutate(
      {
        data: {
          name: text('name'),
          description: text('description') || undefined,
          clusterId: text('clusterId'),
          namespace: text('namespace') || undefined,
        },
      },
      {
        onSuccess: (res) => {
          void queryClient.invalidateQueries({ queryKey: getListProjectsQueryKey() })
          void navigate({ to: '/projects/$projectId', params: { projectId: successData(res).id } })
        },
        onError: form.fail,
      },
    )
  }

  return (
    <form ref={form.formRef} onSubmit={submit} className="flex max-w-2xl flex-col gap-6">
      <p className="text-sm text-muted-foreground">
        Velrod makes the project a namespace of its own on the cluster, ready for the services you deploy to it.
      </p>
      <FormErrors title="Couldn't create the project" errors={form.errors} />
      <TextField
        id="project-name"
        name="name"
        label={labels.name}
        maxLength={50}
        autoComplete="off"
        constraintMessage="Enter a name of up to 50 characters."
        value={name}
        onChange={(e) => {
          setName(e.currentTarget.value)
          // What the server said was of the namespace the last name gave
          if (namespace === undefined) form.field('namespace').onEdit('namespace')
        }}
        {...form.field('name')}
      />
      <TextField
        id="project-description"
        name="description"
        label={labels.description}
        hint="A line about what it's for."
        maxLength={280}
        autoComplete="off"
        optional
        constraintMessage="Keep it to 280 characters."
        {...form.field('description')}
      />
      <ClusterField
        id="project-clusterId"
        label={labels.clusterId}
        hint="Where its services run."
        clusters={clusters}
        constraintMessage="Choose the cluster it runs on."
        {...form.field('clusterId')}
      />
      <TextField
        id="project-namespace"
        name="namespace"
        label={labels.namespace}
        hint="Its namespace on the cluster, which the cluster mustn't have already. Velrod suggests one from the name."
        maxLength={63}
        pattern="[a-z0-9]([a-z0-9\-]*[a-z0-9])?"
        autoComplete="off"
        spellCheck={false}
        className="font-mono"
        constraintMessage="Use lowercase letters, digits and hyphens, starting and ending with a letter or digit."
        placeholder="acme-store-production"
        value={namespace ?? (name.trim() ? namespaceFor(name) : '')}
        onChange={(e) => setNamespace(e.currentTarget.value)}
        {...form.field('namespace')}
      />
      {/* Secondary first, so the primary action sits at the end of the row, as in dialogs */}
      <div className="flex flex-wrap gap-2">
        <Link to="/projects" className={buttonVariants({ variant: 'outline' })}>
          Cancel
        </Link>
        {/* Not disabled while it's made, which would drop focus: a second submit waits instead */}
        <Button type="submit" aria-disabled={create.isPending} className="aria-disabled:opacity-50">
          {create.isPending ? 'Creating the project…' : 'Create project'}
        </Button>
      </div>
      <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
    </form>
  )
}
