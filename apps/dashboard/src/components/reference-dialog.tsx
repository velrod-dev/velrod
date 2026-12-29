import { Autocomplete } from '@base-ui/react/autocomplete'
import { useQueries, useQuery } from '@tanstack/react-query'
import { SearchIcon, XIcon } from 'lucide-react'
import { useId, useImperativeHandle, useRef, useState, type Ref } from 'react'
import { createPortal } from 'react-dom'
import type { Service } from '@/api/api.gen'
import { modalClass } from '@/components/confirm-dialog'
import { Button } from '@/components/ui/button'
import { servicesQuery } from '@/lib/services'
import { givenVariables, reference, shared, sharedVariablesQuery, variablesQuery } from '@/lib/variables'
import { cn } from '@/lib/utils'

// Whose variables a value can refer to: the project's services', and its own service's, once that's there
export type Refers = { projectId: string; service?: Service }

// Own are the service's variables as they're edited, but for the one being given a value
type Opened = { own: string[]; onPick: (text: string) => void }
export type ReferenceDialogHandle = { open: (to: Opened) => void }

type Item = { value: string; key: string; text: string; about?: string }
type Group = { value: string; label: string; items: Item[] }

/** Every variable a value can take in, by the service that has it, to search and pick one of, which hands it over as text. */
export function ReferenceDialog({ ref, refers }: { ref: Ref<ReferenceDialogHandle>; refers: Refers }) {
  const dialogRef = useRef<HTMLDialogElement>(null)
  const id = useId()
  const [opened, setOpened] = useState<Opened & { n: number }>()
  useImperativeHandle(ref, () => ({
    open: (to) => {
      setOpened((o) => ({ ...to, n: (o?.n ?? 0) + 1 }))
      dialogRef.current?.showModal()
    },
  }))
  // Outside the form whose field it's for, which Enter in the search, or closing it, would submit
  return createPortal(
    <dialog
      ref={dialogRef}
      aria-labelledby={`${id}-title`}
      onClose={() => setOpened(undefined)}
      // Clicking outside closes it too, where browsers support closedby; Esc does everywhere
      {...({ closedby: 'any' } as object)}
      className={modalClass}
    >
      <header className="flex shrink-0 items-start gap-2 px-5 pt-4 pb-3">
        <div className="flex min-w-0 flex-1 flex-col gap-1">
          <h1 id={`${id}-title`} className="text-base font-medium">
            Insert a reference
          </h1>
          <p className="text-pretty text-muted-foreground">The value takes in the variable you pick, and follows it when it changes.</p>
        </div>
        <Button type="button" variant="ghost" size="icon-sm" className="-me-1.5 pointer-coarse:size-10" onClick={() => dialogRef.current?.close()}>
          <XIcon aria-hidden="true" />
          <span className="sr-only">Close</span>
        </Button>
      </header>
      {/* Read only while it's open, as each service's variables are asked for */}
      {opened ? (
        <References
          key={opened.n}
          refers={refers}
          own={opened.own}
          onPick={(text) => {
            dialogRef.current?.close()
            opened.onPick(text)
          }}
        />
      ) : null}
    </dialog>,
    document.body,
  )
}

const about: Record<string, string> = {
  VELROD_HOST: 'Address in the project',
  VELROD_PORT: 'First port',
  VELROD_DOMAIN: 'First domain',
}

function References({ refers: { projectId, service }, own, onPick }: { refers: Refers; own: string[]; onPick: (text: string) => void }) {
  const { data: services = [] } = useQuery(servicesQuery(projectId))
  const others = services.filter((s) => s.id !== service?.id && !s.deleting && s.hostname !== shared)
  const theirs = useQueries({ queries: others.map((s) => variablesQuery(s.id)) })
  const { data: ofProject = [] } = useQuery(sharedVariablesQuery(projectId))

  const group = (label: string, from: string | undefined, keys: string[]): Group => ({
    value: from ?? 'this service',
    label,
    items: [...new Set(keys)].map((key) => ({ value: `${from ?? ''}.${key}`, key, text: reference(key, from), about: about[key] })),
  })
  const groups = [
    ...others.map((s, i) => group(s.name, s.hostname, [...(theirs[i].data ?? []).map((v) => v.key), ...givenVariables(s)])),
    group('Shared variables', shared, ofProject.map((v) => v.key)),
    group('This service', undefined, [...own, ...(service ? givenVariables(service) : [])]),
  ].filter((g) => g.items.length > 0)
  const names = new Map(groups.flatMap((g) => g.items.map((i) => [i.value, g.label])))

  return (
    <Autocomplete.Root
      open
      inline
      items={groups}
      autoHighlight="always"
      keepHighlight
      // By the service's name too, so typing it lists what it has
      itemToStringValue={(i: Item) => `${names.get(i.value) ?? ''} ${i.key} ${i.text}`}
    >
      <div className="relative shrink-0 border-y">
        <SearchIcon aria-hidden="true" className="pointer-events-none absolute start-5 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" />
        <Autocomplete.Input
          aria-label="Search variables"
          placeholder="Search by service or variable"
          autoFocus
          className="h-11 w-full bg-transparent ps-11 pe-5 text-base outline-none placeholder:text-muted-foreground focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset md:text-sm"
        />
      </div>
      <Autocomplete.Empty className="px-5 py-6 text-muted-foreground empty:hidden">
        {groups.length === 0
          ? "There's nothing to refer to yet. The variables of the project's other services, and its shared ones, show here."
          : 'No variable matches.'}
      </Autocomplete.Empty>
      <Autocomplete.List className="min-h-0 flex-1 scroll-py-10 overflow-y-auto overscroll-contain pb-2 data-empty:hidden">
        {(g: Group) => (
          <Autocomplete.Group key={g.value} items={g.items}>
            <Autocomplete.GroupLabel className="sticky top-0 flex items-baseline gap-2 bg-popover px-5 pt-3 pb-1 text-xs font-medium text-muted-foreground">
              {g.label}
            </Autocomplete.GroupLabel>
            <Autocomplete.Collection>
              {(i: Item) => (
                <Autocomplete.Item
                  key={i.value}
                  value={i}
                  onClick={() => onPick(i.text)}
                  className={cn(
                    'group mx-2 flex min-h-8 cursor-default flex-wrap items-center justify-between gap-x-4 rounded-md px-3 py-1 outline-none select-none',
                    'data-highlighted:bg-accent data-highlighted:text-accent-foreground forced-colors:data-highlighted:outline-2 forced-colors:data-highlighted:outline-solid',
                  )}
                >
                  <span className="min-w-0 font-mono text-xs wrap-anywhere">{i.key}</span>
                  <span className={cn('min-w-0 text-xs wrap-anywhere text-muted-foreground group-data-highlighted:text-accent-foreground', !i.about && 'font-mono')}>{i.about ?? i.text}</span>
                </Autocomplete.Item>
              )}
            </Autocomplete.Collection>
          </Autocomplete.Group>
        )}
      </Autocomplete.List>
    </Autocomplete.Root>
  )
}
