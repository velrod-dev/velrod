import { useQueries, useQuery } from '@tanstack/react-query'
import { LinkIcon } from 'lucide-react'
import { useRef, type RefObject } from 'react'
import type { Service } from '@/api/api.gen'
import { TextAreaField } from '@/components/form-field'
import { Button } from '@/components/ui/button'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSub,
  DropdownMenuSubContent,
  DropdownMenuSubTrigger,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { parseEnv } from '@/lib/env'
import { identifierInput } from '@/lib/forms'
import { servicesQuery } from '@/lib/services'
import { givenVariables, reference, shared, sharedVariablesQuery, variablesQuery } from '@/lib/variables'

// Whose variables a field's can refer to: the project's services', and its own service's, once that's there
export type Refers = { projectId: string; service?: Service }

/**
 * Variables as a .env file: one KEY=value a line, as you'd paste it. Lines it can't read show below it once it's been left,
 * and hold the form back. Those that can refer to others say how, with a menu that puts a reference where the caret was.
 */
export function EnvField({
  id,
  value,
  onChange,
  hint,
  rows = 6,
  refers,
  serverError,
  onEdit,
}: {
  id: string
  value: string
  onChange: (text: string) => void
  hint: string
  rows?: number
  refers?: Refers
  serverError?: string
  onEdit?: (name: string) => void
}) {
  const field = useRef<HTMLTextAreaElement>(null)
  // Where the caret was as the field was left, which opening the menu does
  const caret = useRef<[number, number]>(undefined)
  const { variables, errors } = parseEnv(value)

  const insert = (text: string) => {
    const el = field.current
    if (!el) return
    const [start, end] = caret.current ?? [el.value.length, el.value.length]
    el.setRangeText(text, start, end, 'end')
    caret.current = [el.selectionStart, el.selectionEnd]
    // As if typed, so the form sees it too
    el.dispatchEvent(new Event('input', { bubbles: true }))
  }

  return (
    <div className="flex flex-col gap-2">
      <TextAreaField
        ref={field}
        id={id}
        name="variables"
        label="Variables"
        hint={
          refers ? (
            <>
              {hint} A value can use another service's variable, as{' '}
              <span className="font-mono text-xs wrap-anywhere">{reference('DATABASE_URL', 'postgres')}</span>.
            </>
          ) : (
            hint
          )
        }
        message={serverError ?? errors.join(' ')}
        rows={rows}
        {...identifierInput}
        className="min-h-24"
        placeholder={'DATABASE_URL=postgres://db:5432/shop\nLOG_LEVEL=info'}
        value={value}
        onChange={(e) => {
          onChange(e.currentTarget.value)
          onEdit?.('variables')
        }}
        onBlur={(e) => {
          caret.current = [e.currentTarget.selectionStart, e.currentTarget.selectionEnd]
        }}
      />
      {refers ? <InsertReference {...refers} own={Object.keys(variables)} onPick={insert} field={field} /> : null}
    </div>
  )
}

// Every variable a value can take in, by what has it
function InsertReference({
  projectId,
  service,
  own,
  onPick,
  field,
}: Refers & { own: string[]; onPick: (text: string) => void; field: RefObject<HTMLElement | null> }) {
  const picked = useRef(false)
  const { data: services = [] } = useQuery(servicesQuery(projectId))
  const others = services.filter((s) => s.id !== service?.id && !s.deleting && s.hostname !== shared)
  const theirs = useQueries({ queries: others.map((s) => variablesQuery(s.id)) })
  const { data: projects = [] } = useQuery(sharedVariablesQuery(projectId))

  const groups: { label: string; from?: string; keys: string[] }[] = [
    ...others.map((s, i) => ({ label: s.name, from: s.hostname, keys: [...(theirs[i].data ?? []).map((v) => v.key), ...givenVariables(s)] })),
    { label: 'Shared variables', from: shared, keys: projects.map((v) => v.key) },
    { label: 'This service', keys: [...own, ...(service ? givenVariables(service) : [])] },
  ].filter((g) => g.keys.length > 0)
  if (groups.length === 0) return null
  // Once one's picked, typing goes on after it. Both menus close then, each with its own say in where focus goes
  const back = () => (picked.current ? field.current : true)

  return (
    <DropdownMenu
      onOpenChange={(open) => {
        if (open) picked.current = false
      }}
    >
      <DropdownMenuTrigger render={<Button type="button" variant="outline" size="sm" className="self-start" />}>
        <LinkIcon aria-hidden="true" />
        Insert a reference
      </DropdownMenuTrigger>
      <DropdownMenuContent className="w-max max-w-72" finalFocus={back}>
        {groups.map(({ label, from, keys }) => (
          <DropdownMenuSub key={from ?? ''}>
            <DropdownMenuSubTrigger>
              <span className="min-w-0 wrap-anywhere">{label}</span>
            </DropdownMenuSubTrigger>
            <DropdownMenuSubContent className="max-w-80" finalFocus={back}>
              {[...new Set(keys)].map((key) => (
                <DropdownMenuItem
                  key={key}
                  className="font-mono text-xs wrap-anywhere"
                  onClick={() => {
                    picked.current = true
                    onPick(reference(key, from))
                  }}
                >
                  {key}
                </DropdownMenuItem>
              ))}
            </DropdownMenuSubContent>
          </DropdownMenuSub>
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
