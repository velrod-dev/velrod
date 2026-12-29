import type { ReactNode, RefObject } from 'react'
import { TextAreaField } from '@/components/form-field'
import { rememberCaret } from '@/lib/caret'
import { parseEnv } from '@/lib/env'
import { identifierInput } from '@/lib/forms'

/**
 * Variables as a .env file: one KEY=value a line, as you'd paste it. Lines it can't read show below it once it's been left,
 * and hold the form back.
 */
export function EnvField({
  ref,
  id,
  value,
  onChange,
  hint,
  serverError,
  onEdit,
}: {
  ref: RefObject<HTMLTextAreaElement | null>
  id: string
  value: string
  onChange: (text: string) => void
  hint: ReactNode
  serverError?: string
  onEdit?: (name: string) => void
}) {
  return (
    <TextAreaField
      ref={ref}
      id={id}
      name="variables"
      label="Variables, as a .env file"
      hint={hint}
      message={serverError ?? parseEnv(value).errors.join(' ')}
      rows={10}
      {...identifierInput}
      className="min-h-48"
      placeholder={'DATABASE_URL=postgres://db:5432/shop\nLOG_LEVEL=info'}
      value={value}
      onChange={(e) => {
        onChange(e.currentTarget.value)
        onEdit?.('variables')
      }}
      onBlur={(e) => rememberCaret(e.currentTarget)}
    />
  )
}
