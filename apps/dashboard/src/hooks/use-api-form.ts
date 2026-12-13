import { useRef, useState } from 'react'
import { useFieldValidity } from '@/hooks/use-field-validity'
import { useServerErrors } from '@/hooks/use-server-errors'

/**
 * What a form that submits to the API needs: its fields marked invalid as they become so, and announced; the field
 * errors of a rejected submit on the fields they name; and the rest listed for FormErrors. labels gives the name each
 * field's message continues, as in "Email already has an account".
 */
export function useApiForm<Field extends string>(labels: Record<Field, string>) {
  const formRef = useRef<HTMLFormElement>(null)
  const announcerRef = useRef<HTMLDivElement>(null)
  useFieldValidity(formRef, announcerRef)
  const serverErrors = useServerErrors(labels)
  const [errors, setErrors] = useState<string[]>([])
  return {
    formRef,
    announcerRef,
    // What a rejected submit said that's on no field
    errors,
    // A field's error from the server, gone once the person edits it, for its TextField
    field: (name: Field) => ({ serverError: serverErrors.errors[name], onEdit: serverErrors.clear }),
    // As a submit starts, what the last one said no longer applies
    start: () => setErrors([]),
    // A rejected submit: the fields it names are marked, and the first focused; the rest are listed
    fail: (err: Error) => {
      if (formRef.current) setErrors(serverErrors.show(formRef.current, err))
    },
  }
}
