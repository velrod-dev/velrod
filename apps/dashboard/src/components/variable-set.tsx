import { useMutation } from '@tanstack/react-query'
import { PencilIcon } from 'lucide-react'
import { useRef, useState, type ComponentProps, type FormEvent } from 'react'
import type { Variable } from '@/api/api.gen'
import { EnvField } from '@/components/env-field'
import { FormErrors } from '@/components/form-field'
import { Notice } from '@/components/notice'
import { Deploy } from '@/components/operate'
import { Button } from '@/components/ui/button'
import { useApiForm } from '@/hooks/use-api-form'
import { formatEnv, parseEnv } from '@/lib/env'
import { plural } from '@/lib/clusters'

type Editing = Pick<ComponentProps<typeof EnvField>, 'id' | 'hint' | 'refers'> & {
  // Makes them the ones given, and returns them
  save: (items: Variable[]) => Promise<Variable[]>
  // What's next once they're saved, after how many there are
  next: string
}

/**
 * Variables by name, their values kept back, but for what they refer to. Editing reads them out once, as a .env file to
 * change or paste over.
 */
export function VariableSet({
  variables,
  reveal,
  ...editing
}: Editing & {
  variables: Variable[]
  // Reads them with their values
  reveal: () => Promise<Variable[]>
}) {
  const [text, setText] = useState<string>()
  const [notice, setNotice] = useState('')
  const editRef = useRef<HTMLButtonElement>(null)
  const read = useMutation({ mutationFn: reveal })

  const edit = () => {
    if (read.isPending) return
    read.mutate(undefined, {
      onSuccess: (items) => setText(formatEnv(Object.fromEntries(items.map((v) => [v.key, v.value ?? ''])))),
    })
  }

  if (text !== undefined) {
    return (
      <VariablesEditor
        {...editing}
        initial={text}
        onDone={(message) => {
          setText(undefined)
          setNotice(message)
          // The editor's gone, so focus goes back to what opens it
          requestAnimationFrame(() => editRef.current?.focus())
        }}
      />
    )
  }

  return (
    <div className="flex flex-col gap-4">
      <Notice message={notice} />
      {variables.length === 0 ? (
        <p className="text-sm text-muted-foreground">No variables yet.</p>
      ) : (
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
      )}
      <Deploy>
        <div className="flex flex-col gap-2">
          <Button ref={editRef} variant="outline" className="self-start aria-disabled:opacity-50" aria-disabled={read.isPending} onClick={edit}>
            <PencilIcon aria-hidden="true" />
            {read.isPending ? 'Reading them…' : variables.length === 0 ? 'Add variables' : 'Edit variables'}
          </Button>
          {read.error ? <FormErrors title="Couldn't read the variables" errors={[read.error.message]} /> : null}
        </div>
      </Deploy>
    </div>
  )
}

function VariablesEditor({ save, next, initial, onDone, ...field }: Editing & { initial: string; onDone: (message: string) => void }) {
  const saving = useMutation({ mutationFn: save })
  const form = useApiForm({ variables: 'Variables' })
  const [text, setText] = useState(initial)

  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    if (saving.isPending) return
    form.start()
    saving.mutate(
      Object.entries(parseEnv(text).variables).map(([key, value]) => ({ key, value })),
      {
        onSuccess: (items) => onDone(`Saved ${plural(items.length, 'variable', 'variables')}. ${next}`),
        onError: form.fail,
      },
    )
  }

  return (
    <form ref={form.formRef} onSubmit={submit} className="flex flex-col gap-4">
      <FormErrors title="Couldn't save the variables" errors={form.errors} />
      <EnvField {...field} value={text} onChange={setText} rows={10} {...form.field('variables')} />
      {/* Secondary first, so the primary action sits at the end of the row, as in dialogs */}
      <div className="flex flex-wrap gap-2">
        <Button type="button" variant="outline" onClick={() => onDone('')}>
          Cancel
        </Button>
        <Button type="submit" aria-disabled={saving.isPending} className="aria-disabled:opacity-50">
          {saving.isPending ? 'Saving…' : 'Save variables'}
        </Button>
      </div>
      <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
    </form>
  )
}
