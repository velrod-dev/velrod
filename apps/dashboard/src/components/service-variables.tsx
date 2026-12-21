import { useQueryClient, useSuspenseQuery } from '@tanstack/react-query'
import { PencilIcon } from 'lucide-react'
import { useRef, useState, type FormEvent } from 'react'
import {
  getGetServiceQueryKey,
  getListAllServicesQueryKey,
  getListServicesQueryKey,
  getListVariablesQueryKey,
  listVariables,
  useRevealVariables,
  useSetVariables,
  type Service,
} from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { FormErrors } from '@/components/form-field'
import { Notice } from '@/components/notice'
import { Deploy } from '@/components/operate'
import { EnvField } from '@/components/service-fields'
import { Button } from '@/components/ui/button'
import { useApiForm } from '@/hooks/use-api-form'
import { formatEnv, parseEnv } from '@/lib/env'
import { plural } from '@/lib/clusters'

const variablesQuery = (serviceId: string) => ({
  queryKey: getListVariablesQueryKey(serviceId),
  queryFn: async ({ signal }: { signal: AbortSignal }) => successData(await listVariables(serviceId, { signal })).items,
})

/**
 * The service's variables by name, their values kept back. Editing reads them out once, as a .env file to change or
 * paste over; saving changes the draft, which its replicas get once it's deployed.
 */
export function ServiceVariables({ service }: { service: Service }) {
  const { data: variables } = useSuspenseQuery(variablesQuery(service.id))
  const [editing, setEditing] = useState<string>()
  const [notice, setNotice] = useState('')
  const editRef = useRef<HTMLButtonElement>(null)
  const reveal = useRevealVariables()

  const startEditing = () => {
    if (reveal.isPending) return
    reveal.mutate(
      { serviceId: service.id },
      {
        onSuccess: (res) =>
          setEditing(formatEnv(Object.fromEntries(successData(res).items.map((v) => [v.key, v.value ?? ''])))),
      },
    )
  }

  if (editing !== undefined) {
    return (
      <VariablesEditor
        service={service}
        initial={editing}
        onDone={(message) => {
          setEditing(undefined)
          setNotice(message)
          // The editor's gone, so focus goes back to what opens it
          requestAnimationFrame(() => editRef.current?.focus())
        }}
      />
    )
  }

  return (
    <div className="flex flex-col gap-4 px-4 py-4">
      <Notice message={notice} />
      {variables.length === 0 ? (
        <p className="text-sm text-muted-foreground">No variables yet.</p>
      ) : (
        <ul aria-label="Variables" className="flex flex-col rounded-lg border text-sm">
          {variables.map((v) => (
            <li key={v.key} className="flex items-center justify-between gap-4 border-b px-3 py-2 last:border-b-0">
              <span className="min-w-0 font-mono text-xs wrap-anywhere">{v.key}</span>
              <span className="shrink-0 font-mono text-xs text-muted-foreground">
                <span aria-hidden="true">••••••••</span>
                <span className="sr-only">value kept back</span>
              </span>
            </li>
          ))}
        </ul>
      )}
      <Deploy>
        <div className="flex flex-col gap-2">
          <Button ref={editRef} variant="outline" className="self-start aria-disabled:opacity-50" aria-disabled={reveal.isPending} onClick={startEditing}>
            <PencilIcon aria-hidden="true" />
            {reveal.isPending ? 'Reading them…' : variables.length === 0 ? 'Add variables' : 'Edit variables'}
          </Button>
          {reveal.error ? <FormErrors title="Couldn't read the variables" errors={[reveal.error.message]} /> : null}
        </div>
      </Deploy>
    </div>
  )
}

function VariablesEditor({ service, initial, onDone }: { service: Service; initial: string; onDone: (message: string) => void }) {
  const queryClient = useQueryClient()
  const save = useSetVariables()
  const form = useApiForm({ variables: 'Variables' })
  const [text, setText] = useState(initial)

  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    if (save.isPending) return
    form.start()
    const { variables } = parseEnv(text)
    save.mutate(
      { serviceId: service.id, data: { items: Object.entries(variables).map(([key, value]) => ({ key, value })) } },
      {
        onSuccess: (res) => {
          for (const queryKey of [
            getListVariablesQueryKey(service.id),
            getGetServiceQueryKey(service.id),
            getListServicesQueryKey(service.projectId),
            getListAllServicesQueryKey(),
          ]) {
            void queryClient.invalidateQueries({ queryKey })
          }
          const count = successData(res).items.length
          onDone(`Saved ${plural(count, 'variable', 'variables')}. They reach its replicas once it's deployed.`)
        },
        onError: form.fail,
      },
    )
  }

  return (
    <form ref={form.formRef} onSubmit={submit} className="flex flex-col gap-4 px-4 py-4">
      <FormErrors title="Couldn't save the variables" errors={form.errors} />
      <EnvField
        id="service-variables"
        value={text}
        onChange={setText}
        rows={10}
        hint="One KEY=value a line, as in a .env file, which you can paste over these. A variable left out goes."
      />
      {/* Secondary first, so the primary action sits at the end of the row, as in dialogs */}
      <div className="flex flex-wrap gap-2">
        <Button type="button" variant="outline" onClick={() => onDone('')}>
          Cancel
        </Button>
        <Button type="submit" aria-disabled={save.isPending} className="aria-disabled:opacity-50">
          {save.isPending ? 'Saving…' : 'Save variables'}
        </Button>
      </div>
      <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
    </form>
  )
}
