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
  // For one it can do without, whose name can be left empty
  hint?: string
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
  const lone = given.length === 1
  return (
    <ConfirmDialog
      label="Use in a service…"
      title={`Use ${s.name} in a service`}
      intro={lone ? 'Adds its URL as a variable, which follows it if it changes.' : 'Adds these as variables, which follow it if it changes.'}
      confirm={lone ? 'Add variable' : 'Add variables'}
      pendingLabel="Adding…"
      errorTitle={lone ? "It wasn't added." : "They weren't added."}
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
          hint={lone ? 'Gets the variable with its next deploy.' : 'Gets the variables with its next deploy.'}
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
        <div className={cn('grid items-start gap-5', !lone && 'sm:grid-cols-2')}>
          {given.map((g) => (
            <TextField
              key={g.key}
              id={`${id}-${g.key}`}
              name={g.key}
              label={g.label}
              hint={g.hint ?? (lone ? 'The name the service reads it by.' : undefined)}
              optional={g.hint !== undefined}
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
