import { EyeIcon, LinkIcon, PlusIcon, XIcon } from 'lucide-react'
import { useId, useRef, type ReactNode } from 'react'
import { EnvField } from '@/components/env-field'
import { FormErrors, TextAreaField, TextField } from '@/components/form-field'
import { ReferenceDialog, type ReferenceDialogHandle, type Refers } from '@/components/reference-dialog'
import { Button } from '@/components/ui/button'
import type { FormField } from '@/components/volume-fields'
import type { VariableRow, VariablesEditing } from '@/hooks/use-variables-editor'
import { insertAtCaret, rememberCaret } from '@/lib/caret'
import { parseEnv } from '@/lib/env'
import { identifierInput } from '@/lib/forms'
import { reference } from '@/lib/variables'

/**
 * Variables to edit, inside a form: a name and a value each, or all of them in a raw editor, as a .env file. Those that can
 * refer to others take a reference where the caret was, picked from a dialog.
 */
export function VariablesEditor({ editing, refers, field }: { editing: VariablesEditing; refers?: Refers; field: FormField }) {
  const id = useId()
  const { rows, raw } = editing
  const listRef = useRef<HTMLUListElement>(null)
  const rawRef = useRef<HTMLTextAreaElement>(null)
  const addRef = useRef<HTMLButtonElement>(null)
  const pickRef = useRef<ReferenceDialogHandle>(null)

  const names = (but?: VariableRow) => rows.filter((r) => r !== but && r.name.trim() !== '').map((r) => r.name.trim())
  const nameOf = (row: VariableRow) => document.getElementById(`${id}-${row.key}-name`)
  const add = () => {
    const row = editing.add()
    requestAnimationFrame(() => nameOf(row)?.focus())
  }
  const toRows = () => {
    // What it can't read would be lost, so it says what that is and stays. What the server refused goes along, to be put right
    if (parseEnv(raw ?? '').errors.length > 0) {
      rawRef.current?.reportValidity()
      return
    }
    field('variables').onEdit?.('variables')
    editing.toRows()
  }

  return (
    <div className="@container flex flex-col gap-4">
      <div className="flex flex-wrap items-start justify-between gap-x-4 gap-y-2">
        <p className="min-w-0 flex-1 basis-64 text-sm text-pretty text-muted-foreground">
          {refers ? (
            <>
              A value can use another service's variable, as{' '}
              <span className="font-mono text-xs wrap-anywhere">{reference('DATABASE_URL', 'postgres')}</span>. Velrod keeps them encrypted.
            </>
          ) : (
            'Velrod keeps them encrypted.'
          )}
        </p>
        <div className="flex flex-wrap gap-2">
          {raw === undefined && editing.hidden ? (
            <Button type="button" size="sm" variant="outline" aria-disabled={editing.reading} onClick={() => !editing.reading && editing.show()} className="aria-disabled:opacity-50">
              <EyeIcon aria-hidden="true" />
              Show values
            </Button>
          ) : null}
          {/* One button for both ways, which keeps focus as they change places */}
          <Button
            type="button"
            size="sm"
            variant="outline"
            aria-disabled={editing.reading}
            onClick={() => !editing.reading && (raw === undefined ? editing.toRaw() : toRows())}
            className="aria-disabled:opacity-50"
          >
            {raw === undefined ? 'Raw editor' : 'Name and value fields'}
          </Button>
        </div>
      </div>
      {editing.error ? <FormErrors title="Couldn't read the values" errors={[editing.error]} /> : null}
      {raw === undefined ? (
        <>
          <ul ref={listRef} aria-label="Variables" className="flex flex-col gap-4 @lg:gap-2">
            {rows.length > 0 ? (
              // Each field says which it is by itself, so to a screen reader these would only repeat it
              <li aria-hidden="true" className="hidden gap-2 text-sm font-medium @lg:grid @lg:grid-cols-[minmax(0,2fr)_minmax(0,3fr)_auto]">
                <span>Name</span>
                <span>Value</span>
                <span className={refers ? 'w-18' : 'w-8'} />
              </li>
            ) : null}
            {rows.map((r, i) => (
              <Row
                key={r.key}
                id={`${id}-${r.key}`}
                row={r}
                place={i + 1}
                taken={names(r)}
                editing={editing}
                field={field}
                onRefer={refers ? (el) => pickRef.current?.open({ own: names(r), onPick: (text) => insertAtCaret(el, text) }) : undefined}
                onRemove={() => {
                  editing.remove(r.key)
                  // The row and its button go, so focus moves to what stays
                  addRef.current?.focus()
                }}
              />
            ))}
          </ul>
          <div>
            <Button ref={addRef} type="button" variant="outline" onClick={add}>
              <PlusIcon aria-hidden="true" />
              Add variable
            </Button>
          </div>
        </>
      ) : (
        <>
          <EnvField
            ref={rawRef}
            id={`${id}-raw`}
            value={raw}
            onChange={editing.changeRaw}
            hint="One KEY=value per line. Removing a line removes the variable."
            {...field('variables')}
          />
          {refers ? (
            <div>
              <Button
                type="button"
                variant="outline"
                onClick={() =>
                  pickRef.current?.open({
                    own: Object.keys(parseEnv(raw).variables),
                    onPick: (text) => rawRef.current && insertAtCaret(rawRef.current, text),
                  })
                }
              >
                <LinkIcon aria-hidden="true" />
                Insert a reference
              </Button>
            </div>
          ) : null}
        </>
      )}
      {refers ? <ReferenceDialog ref={pickRef} refers={refers} /> : null}
    </div>
  )
}

// One variable: its name, its value, which is one line until it's given more, and what can be done with it
function Row({
  id,
  row: r,
  place,
  taken,
  editing,
  field,
  onRefer,
  onRemove,
}: {
  id: string
  row: VariableRow
  place: number
  // The other rows' names
  taken: string[]
  editing: VariablesEditing
  field: FormField
  onRefer?: (value: HTMLTextAreaElement) => void
  onRemove: () => void
}) {
  const valueRef = useRef<HTMLTextAreaElement>(null)
  const name = r.name.trim()
  const { serverError, onEdit } = field(`variables.${name}`)
  const called: ReactNode = name || `variable ${place}`
  return (
    <li className="grid grid-cols-[minmax(0,1fr)_auto] items-start gap-2 @lg:grid-cols-[minmax(0,2fr)_minmax(0,3fr)_auto]">
      <TextField
        id={`${id}-name`}
        name="variable-name"
        label={`Name of variable ${place}`}
        hideLabel
        optional={r.value === ''}
        {...identifierInput}
        pattern="\s*[A-Za-z_][A-Za-z0-9_]*\s*"
        className="font-mono"
        placeholder="LOG_LEVEL"
        constraintMessage="Use letters, digits and underscores, not starting with a digit."
        problem={name !== '' && taken.includes(name) ? `Another variable is called ${name}.` : undefined}
        value={r.name}
        onChange={(e) => editing.change(r.key, { name: e.currentTarget.value })}
        onEdit={() => onEdit?.(`variables.${name}`)}
        onPaste={(e) => {
          const { variables, errors } = parseEnv(e.clipboardData.getData('text'))
          if (errors.length > 0 || Object.keys(variables).length === 0) return
          e.preventDefault()
          editing.spread(r.key, variables)
        }}
      />
      <div className="col-span-2 @lg:col-span-1 @lg:col-start-2 @lg:row-start-1">
        <TextAreaField
          ref={valueRef}
          id={`${id}-value`}
          name={`variables.${name}`}
          label={`Value of ${name || `variable ${place}`}`}
          hideLabel
          message={serverError}
          rows={1}
          {...identifierInput}
          // It grows with what it holds, so there's nothing to drag
          className="min-h-9 resize-none pointer-coarse:min-h-12"
          placeholder={r.value === undefined ? (r.saved?.references ? `From ${r.saved.references.join(', ')}` : 'Hidden') : 'info'}
          value={r.value ?? ''}
          onChange={(e) => {
            editing.change(r.key, { value: e.currentTarget.value })
            onEdit?.(`variables.${name}`)
          }}
          onBlur={(e) => rememberCaret(e.currentTarget)}
          onKeyDown={(e) => {
            // As in any field of one line. With Shift it starts another, which few values have
            if (e.key !== 'Enter' || e.shiftKey || e.nativeEvent.isComposing) return
            e.preventDefault()
            e.currentTarget.form?.requestSubmit()
          }}
        />
      </div>
      <div className="col-start-2 row-start-1 flex gap-1 @lg:col-start-3">
        {onRefer ? (
          <Button type="button" variant="ghost" size="icon" className="h-9 text-muted-foreground pointer-coarse:size-12" onClick={() => valueRef.current && onRefer(valueRef.current)}>
            <LinkIcon aria-hidden="true" />
            <span className="sr-only">Insert a reference in {called}</span>
          </Button>
        ) : null}
        <Button type="button" variant="ghost" size="icon" className="h-9 text-muted-foreground pointer-coarse:size-12" onClick={onRemove}>
          <XIcon aria-hidden="true" />
          <span className="sr-only">Remove {called}</span>
        </Button>
      </div>
    </li>
  )
}
