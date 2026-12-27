import { useQuery, useQueryClient, useSuspenseQuery } from '@tanstack/react-query'
import { createFileRoute, useNavigate, useRouter } from '@tanstack/react-router'
import { Trash2Icon } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { getGetClusterSuspenseQueryOptions, getListProjectsQueryKey, useDeleteProject, useUpdateProject, type Project } from '@/api/api.gen'
import { DeleteByName } from '@/components/delete-by-name'
import { FormErrors, TextField } from '@/components/form-field'
import { Notice } from '@/components/notice'
import { Deploy } from '@/components/operate'
import { ProjectEnvironment } from '@/components/project-environment'
import { ProjectVariables } from '@/components/project-variables'
import { ProjectVolumes } from '@/components/project-volumes'
import { StateBadge } from '@/components/state-badge'
import { Button } from '@/components/ui/button'
import { useApiForm } from '@/hooks/use-api-form'
import { projectQuery, projectState } from '@/lib/projects'
import { servicesQuery } from '@/lib/services'
import { nodesQuery } from '@/lib/metrics'
import { sharedVariablesQuery } from '@/lib/variables'
import { volumeNames, volumesQuery } from '@/lib/volumes'

// The project's settings, and where it runs, which anyone can read; its name, description and deletion, for people who
// may deploy
export const Route = createFileRoute('/_signed-in/projects/$projectId/settings')({
  loader: async ({ context: { queryClient }, params: { projectId } }) => {
    const project = await queryClient.query(projectQuery(projectId))
    await Promise.all([
      queryClient.query(getGetClusterSuspenseQueryOptions(project.environment.clusterId)),
      queryClient.query(nodesQuery()),
      queryClient.query(servicesQuery(projectId)),
      queryClient.query(volumesQuery()),
      queryClient.query(sharedVariablesQuery(projectId)),
    ])
  },
  head: () => ({ meta: [{ title: 'Settings | Velrod' }] }),
  component: ProjectSettings,
})

function ProjectSettings() {
  const { projectId } = Route.useParams()
  const { data: project } = useSuspenseQuery(projectQuery(projectId))
  const state = projectState(project)
  // Kept here, as the form starts afresh once what it saved comes back
  const [saved, setSaved] = useState('')
  return (
    <div className="flex max-w-2xl flex-col gap-8">
      <h2 className="text-[0.9375rem] font-medium">Settings</h2>
      {state ? (
        <section aria-label="State" className="flex flex-col gap-1 text-sm">
          <StateBadge state={state} />
          <p className="text-muted-foreground">{state.detail ?? "Its settings can't change while Velrod deletes it."}</p>
        </section>
      ) : (
        <Deploy>
          {/* A new form for each version of the project, so what's saved shows as it is */}
          <Details key={`${project.name}\n${project.description}`} project={project} saved={saved} onSaved={setSaved} />
        </Deploy>
      )}
      <ProjectEnvironment project={project} />
      <ProjectVariables project={project} />
      <ProjectVolumes project={project} />
      {state ? null : (
        <Deploy>
          <DeleteProject project={project} />
        </Deploy>
      )}
    </div>
  )
}

// What each field's server message continues, as in "Name is already used by another project"
const labels = { name: 'Name', description: 'Description' }

// The project's name and description
function Details({ project, saved, onSaved }: { project: Project; saved: string; onSaved: (note: string) => void }) {
  const queryClient = useQueryClient()
  const router = useRouter()
  const update = useUpdateProject()
  const form = useApiForm(labels)

  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    if (update.isPending) return
    form.start()
    onSaved('')
    const values = new FormData(e.currentTarget)
    update.mutate(
      {
        projectId: project.id,
        data: { name: String(values.get('name')).trim(), description: String(values.get('description')).trim() },
      },
      {
        onSuccess: async () => {
          await queryClient.invalidateQueries({ queryKey: projectQuery(project.id).queryKey })
          void queryClient.invalidateQueries({ queryKey: getListProjectsQueryKey() })
          // The page's heading and title come from its loader, which reads the project again
          await router.invalidate()
          onSaved('Saved.')
        },
        onError: form.fail,
      },
    )
  }

  return (
    <section aria-labelledby="details-heading" className="flex flex-col gap-4">
      <h3 id="details-heading" className="text-sm font-medium">
        Details
      </h3>
      <form ref={form.formRef} onSubmit={submit} className="flex flex-col gap-6">
        <FormErrors title="Couldn't save the project" errors={form.errors} />
        <TextField
          id="project-name"
          name="name"
          label={labels.name}
          maxLength={50}
          autoComplete="off"
          defaultValue={project.name}
          constraintMessage="Enter a name of up to 50 characters."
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
          defaultValue={project.description}
          constraintMessage="Keep it to 280 characters."
          {...form.field('description')}
        />
        <div className="flex flex-wrap items-center gap-3">
          {/* Not disabled while it saves, which would drop focus: a second submit waits instead */}
          <Button type="submit" aria-disabled={update.isPending} className="aria-disabled:opacity-50">
            {update.isPending ? 'Saving…' : 'Save'}
          </Button>
          <Notice message={saved} />
        </div>
        <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
      </form>
    </section>
  )
}

// Deleting the project, with its namespace and everything running in it
function DeleteProject({ project }: { project: Project }) {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const remove = useDeleteProject()
  const env = project.environment
  const { data: held = [] } = useQuery({ ...volumesQuery(), select: (list) => list.filter((v) => v.projectId === project.id && v.made) })
  const data = held.length > 0 ? ` The data in its ${held.length === 1 ? 'volume' : 'volumes'} goes too: ${volumeNames(held)}.` : ''
  return (
    <section aria-labelledby="delete-heading" className="flex flex-col items-start gap-3 rounded-lg border border-destructive/40 p-4">
      <h3 id="delete-heading" className="text-sm font-medium">
        Delete project
      </h3>
      <p className="text-sm text-pretty text-muted-foreground">
        Velrod deletes its namespace, <span className="font-mono text-xs">{env.namespace}</span>, on {env.clusterName},
        with everything running in it, then the project.
      </p>
      <DeleteByName
        name={project.name}
        asksName={held.length > 0}
        label={
          <>
            <Trash2Icon aria-hidden="true" />
            Delete project…
          </>
        }
        title={`Delete ${project.name}?`}
        intro={`Velrod deletes the namespace ${env.namespace} on ${env.clusterName}, with everything running in it, then the project.${data} It can't be undone.`}
        confirm={`Delete ${project.name}`}
        pendingLabel="Deleting…"
        errorTitle={`Velrod didn't delete ${project.name}.`}
        onConfirm={() => remove.mutateAsync({ projectId: project.id })}
        onDone={() => {
          void queryClient.invalidateQueries({ queryKey: getListProjectsQueryKey() })
          void navigate({ to: '/projects', search: { deleting: project.name } })
        }}
      />
    </section>
  )
}
