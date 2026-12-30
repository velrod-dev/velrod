import { useRef, useState } from 'react'
import { useFieldValidity } from '@/hooks/use-field-validity'
import { useServerErrors } from '@/hooks/use-server-errors'
import { validForm } from '@/lib/forms'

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
  // A rejected submit: the fields it names are marked, and the first focused; the rest are listed, and returned
  const fail = (err: Error) => {
    const rest = formRef.current ? serverErrors.show(formRef.current, err) : [err.message]
    setErrors(rest)
    return rest
  }
  return {
    formRef,
    announcerRef,
    // What a rejected submit said that's on no field
    errors,
    // A field's error from the server, gone once the person edits it, for its TextField
    field: (name: Field) => ({ serverError: serverErrors.errors[name], onEdit: serverErrors.clear }),
    // As a submit starts, what the last one said no longer applies
    start: () => setErrors([]),
    fail,
    // For a ConfirmDialog's onOpen: the fields as they were given, with nothing said of the last submit
    reset: () => {
      formRef.current?.reset()
      serverErrors.reset()
      setErrors([])
    },
    // For its onConfirm: sends the form's values once they're filled in, and marks the fields a rejection names
    submit: <T>(send: (values: FormData) => Promise<T>): Promise<T> | undefined => {
      const values = validForm(formRef.current)
      return (
        values &&
        send(values).catch((err: Error) => {
          const rest = fail(err)
          // The dialog says what's on no field
          throw rest.length > 0 ? new Error(rest.join(' '), { cause: err }) : err
        })
      )
    },
  }
}
