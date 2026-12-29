import { useMutation } from '@tanstack/react-query'
import { useState } from 'react'
import type { Variable } from '@/api/api.gen'
import { formatEnv, parseEnv } from '@/lib/env'

// A variable as it's edited. One the server has starts with no value, kept back until it's shown, and saved says what it was
export type VariableRow = { key: number; name: string; value?: string; saved?: Variable }

let nextKey = 0
export const variableRow = (name = '', value = ''): VariableRow => ({ key: nextKey++, name, value })

// With none, one to fill in
const rowsOf = (variables: Variable[]): VariableRow[] =>
  variables.length > 0 ? variables.map((v) => ({ key: nextKey++, name: v.key, value: v.value, saved: v })) : [variableRow()]

const nothing: Variable[] = []

/**
 * Variables being edited: by name and value, a row each, or as a .env file, which goes back and forth. Those the server has
 * are given without their values, which reveal reads once they're needed. They start afresh when what the server has changes,
 * as version says, unless there's something typed to lose.
 */
export function useVariablesEditor({
  variables = nothing,
  version = '',
  reveal,
}: { variables?: Variable[]; version?: string; reveal?: () => Promise<Variable[]> } = {}) {
  const [rows, setRows] = useState(() => rowsOf(variables))
  // The .env file, while they're edited as one
  const [raw, setRaw] = useState<string>()
  const [edited, setEdited] = useState(false)
  const [seen, setSeen] = useState(version)
  const reset = (to: Variable[]) => {
    setRows(rowsOf(to))
    setRaw(undefined)
    setEdited(false)
  }
  if (version !== seen) {
    setSeen(version)
    if (!edited) reset(variables)
  }

  // The rows with every value there, those kept back read from the server
  const read = useMutation({
    mutationFn: async (of: VariableRow[]) => {
      if (!reveal || of.every((r) => r.value !== undefined)) return of
      const values = new Map((await reveal()).map((v) => [v.key, v.value]))
      return of.map((r) => ({ ...r, value: r.value ?? values.get(r.saved?.key ?? '') ?? '' }))
    },
  })

  const edit = (to: VariableRow[]) => {
    setRows(to)
    setEdited(true)
  }
  // Those that say anything, as a row left empty is only somewhere to type
  const filled = rows.filter((r) => r.name.trim() !== '' || r.value)
  const record = (of: VariableRow[]) => Object.fromEntries(of.map((r) => [r.name.trim(), r.value ?? '']))

  return {
    rows,
    raw,
    reading: read.isPending,
    error: read.error?.message,
    // Whether some values are kept back
    hidden: rows.some((r) => r.value === undefined),
    show: () => read.mutate(rows, { onSuccess: setRows }),
    change: (key: number, to: Partial<VariableRow>) => edit(rows.map((r) => (r.key === key ? { ...r, ...to } : r))),
    add: () => {
      const row = variableRow()
      edit([...rows, row])
      return row
    },
    remove: (key: number) => edit(rows.filter((r) => r.key !== key)),
    // Puts variables where the row was, in place of any that have their names, as when a .env file is pasted into it
    spread: (key: number, given: Record<string, string>) =>
      edit(rows.flatMap((r) => (r.key === key ? Object.entries(given).map(([name, value]) => variableRow(name, value)) : r.name in given ? [] : [r]))),
    toRaw: () => read.mutate(filled, { onSuccess: (all) => setRaw(formatEnv(record(all))) }),
    toRows: () => {
      setRows(raw?.trim() ? Object.entries(parseEnv(raw).variables).map(([name, value]) => variableRow(name, value)) : [variableRow()])
      setRaw(undefined)
    },
    changeRaw: (text: string) => {
      setRaw(text)
      setEdited(true)
    },
    // What each field's server message continues: a variable's own name, or while they're one field, that they are
    labels: raw === undefined ? Object.fromEntries(filled.map((r) => [`variables.${r.name.trim()}`, r.name.trim()])) : { variables: 'Variables' },
    // All of them with their values, for a service that has none saved
    record: () => (raw === undefined ? record(filled) : parseEnv(raw).variables),
    // What to save: a value that was kept back stays so, but for one whose name changed, which takes it along
    items: async (): Promise<Variable[]> => {
      if (raw !== undefined) return Object.entries(parseEnv(raw).variables).map(([key, value]) => ({ key, value }))
      const renamed = filled.some((r) => r.value === undefined && r.name.trim() !== r.saved?.key)
      const all = renamed ? await read.mutateAsync(filled) : filled
      return all.map((r) => ({ key: r.name.trim(), value: r.value }))
    },
    reset,
  }
}

export type VariablesEditing = ReturnType<typeof useVariablesEditor>
