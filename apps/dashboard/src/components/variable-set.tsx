import { useMutation } from '@tanstack/react-query'
import { useState, type FormEvent } from 'react'
import type { Variable } from '@/api/api.gen'
import { FormErrors } from '@/components/form-field'
import { Notice } from '@/components/notice'
import type { Refers } from '@/components/reference-dialog'
import { Button } from '@/components/ui/button'
import { VariablesEditor } from '@/components/variables-editor'
import { useAllowed } from '@/hooks/use-allowed'
import { useApiForm } from '@/hooks/use-api-form'
import { useVariablesEditor } from '@/hooks/use-variables-editor'

type Saved = {
  variables: Variable[]
  // Changes with what's saved, though it has the same names
  version?: string
  // Reads them with their values
  reveal: () => Promise<Variable[]>
  // Makes them the ones given, and returns them
  save: (items: Variable[]) => Promise<Variable[]>
  // Once they're saved, where they go from there
  done: string
  refers?: Refers
}

/** Variables that are saved: to edit, for whoever may change them, and else by name, or by what they refer to. */
export function VariableSet(props: Saved) {
  return useAllowed('deploy') ? <VariablesForm {...props} /> : <VariableList variables={props.variables} />
}

function VariablesForm({ variables, version = '', reveal, save, done, refers }: Saved) {
  const editing = useVariablesEditor({ variables, version: JSON.stringify([variables, version]), reveal })
  const saving = useMutation({ mutationFn: async () => save(await editing.items()) })
  const form = useApiForm<string>({ variables: 'Variables', ...editing.labels })
  const [notice, setNotice] = useState('')

  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    if (saving.isPending) return
    form.start()
    setNotice('')
    saving.mutate(undefined, {
      onSuccess: (items) => {
        editing.reset(items)
        setNotice(done)
      },
      onError: form.fail,
    })
  }

  return (
    <form ref={form.formRef} aria-label="Variables" onSubmit={submit} className="flex flex-col gap-4">
      <FormErrors title="Couldn't save the variables" errors={form.errors} />
      <VariablesEditor editing={editing} refers={refers} field={form.field} />
      <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
        <Button type="submit" aria-disabled={saving.isPending} className="aria-disabled:opacity-50">
          {saving.isPending ? 'Saving…' : 'Save'}
        </Button>
        <Notice message={notice} />
      </div>
      <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
    </form>
  )
}

function VariableList({ variables }: { variables: Variable[] }) {
  if (variables.length === 0) return <p className="text-sm text-muted-foreground">No variables yet.</p>
  return (
    <ul aria-label="Variables" className="flex flex-col rounded-lg border text-sm">
      {variables.map((v) => (
        // What it refers to goes below its name before either breaks
        <li key={v.key} className="flex flex-wrap items-center justify-between gap-x-4 gap-y-0.5 border-b px-3 py-2 last:border-b-0">
          <span className="min-w-0 font-mono text-xs wrap-anywhere">{v.key}</span>
          {v.references ? (
            <span className="min-w-0 text-xs text-muted-foreground">
              from <span className="font-mono wrap-anywhere">{v.references.join(', ')}</span>
            </span>
          ) : (
            <span className="shrink-0 font-mono text-xs text-muted-foreground">
              <span aria-hidden="true">••••••••</span>
              <span className="sr-only">value kept back</span>
            </span>
          )}
        </li>
      ))}
    </ul>
  )
}
