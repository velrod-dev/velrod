import { useQuery } from '@tanstack/react-query'
import { useId, useState } from 'react'
import { useAddVariables, type Service } from '@/api/api.gen'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { TextField } from '@/components/form-field'
import { NativeSelectOption } from '@/components/ui/native-select'
import { Picker } from '@/components/volume-fields'
import { useApiForm } from '@/hooks/use-api-form'
import { identifierInput } from '@/lib/forms'
import { nameList } from '@/lib/format'
import { cn } from '@/lib/utils'
import { reference, variablesQuery } from '@/lib/variables'

/** A variable of the service's that another gets a reference to. */
export type Given = {
  key: string
  label: string
  // What the other service reads it by, unless it's told otherwise
  name: string
  hint?: string
  // For one it can do without, which goes without a name
  optional?: boolean
}

/** Gives another service variables that refer to this one's, in place of any it has of those names. */
export function UseInService({
  service: s,
  given,
  others,
  onDone,
}: {
  service: Service
  given: Given[]
  others: Service[]
  onDone: (done: { service: Service; names: string[] }) => void
}) {
  const add = useAddVariables()
  const form = useApiForm({ service: 'The service' })
  const id = useId()
  const [chosen, setChosen] = useState<string>()
  // By key, those someone changed
  const [typed, setTyped] = useState<Record<string, string>>({})
  const nameOf = (g: Given) => (typed[g.key] ?? g.name).trim()
  const target = others.find((o) => o.id === chosen) ?? others[0]
  const { data: variables = [] } = useQuery(variablesQuery(target.id))
  const named = given.filter((g) => nameOf(g))
  const replaced = named.map(nameOf).filter((name) => variables.some((v) => v.key === name))
  const what = given.length === 1 ? 'variable' : 'variables'
  return (
    <ConfirmDialog
      label="Use in a service…"
      title={`Use ${s.name} in a service`}
      intro={`Adds a reference to ${s.name}, which follows it if it changes.`}
      confirm={`Add ${what}`}
      pendingLabel="Adding…"
      errorTitle="Nothing was added."
      formId={`${id}-form`}
      onOpen={() => {
        form.reset()
        setChosen(undefined)
        setTyped({})
      }}
      onConfirm={() =>
        form.submit(async () => {
          const items = named.map((g) => ({ key: nameOf(g), value: reference(g.key, s.hostname) }))
          await add.mutateAsync({ serviceId: target.id, data: { items } })
          return { service: target, names: items.map((i) => i.key) }
        })
      }
      onDone={onDone}
    >
      <form id={`${id}-form`} ref={form.formRef} aria-label={`Use ${s.name} in a service`} onSubmit={(e) => e.preventDefault()} className="flex flex-col gap-5">
        <Picker
          id={`${id}-service`}
          name="service"
          label="Service"
          hint={`Gets the ${what} with its next deploy.`}
          value={target.id}
          onValue={setChosen}
          {...form.field('service')}
        >
          {others.map((o) => (
            <NativeSelectOption key={o.id} value={o.id}>
              {o.name}
            </NativeSelectOption>
          ))}
        </Picker>
        <div className={cn('grid items-start gap-5', given.length > 1 && 'sm:grid-cols-2')}>
          {given.map((g) => (
            <TextField
              key={g.key}
              id={`${id}-${g.key}`}
              name={g.key}
              label={g.label}
              hint={g.hint}
              optional={g.optional}
              maxLength={256}
              pattern="[A-Za-z_][A-Za-z0-9_]*"
              {...identifierInput}
              className="font-mono"
              constraintMessage="Enter letters, digits and underscores, not starting with a digit."
              value={typed[g.key] ?? g.name}
              onChange={(e) => {
                const name = e.currentTarget.value
                setTyped((t) => ({ ...t, [g.key]: name }))
              }}
            />
          ))}
        </div>
        <p role="status" className="text-sm text-pretty wrap-anywhere empty:hidden">
          {replaced.length > 0 ? `Replaces the ${nameList(replaced)} that ${target.name} has.` : null}
        </p>
        <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
      </form>
    </ConfirmDialog>
  )
}
