import { createFileRoute, useRouteContext } from '@tanstack/react-router'
import { useRef, useState, type FormEvent } from 'react'
import { useChangePassword } from '@/api/api.gen'
import { FormErrors, TextField } from '@/components/form-field'
import { Notice } from '@/components/notice'
import { Button } from '@/components/ui/button'
import { useFieldValidity } from '@/hooks/use-field-validity'
import { useServerErrors } from '@/hooks/use-server-errors'

export const Route = createFileRoute('/_signed-in/change-password')({
  staticData: { title: 'Change password' },
  head: () => ({ meta: [{ title: 'Change password | Velrod' }] }),
  component: ChangePasswordPage,
})

// What each field's server message continues, as in "Current password isn't right"
const labels = { currentPassword: 'Current password', password: 'New password' }

function ChangePasswordPage() {
  const email = useRouteContext({ from: '/_signed-in', select: (context) => context.user.email })
  const change = useChangePassword()
  const formRef = useRef<HTMLFormElement>(null)
  const announcerRef = useRef<HTMLDivElement>(null)
  useFieldValidity(formRef, announcerRef)
  const serverErrors = useServerErrors(labels)
  const [formErrors, setFormErrors] = useState<string[]>([])
  const [notice, setNotice] = useState('')

  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    if (change.isPending) return
    setFormErrors([])
    setNotice('')
    const form = new FormData(e.currentTarget)
    change.mutate(
      { data: { currentPassword: String(form.get('currentPassword')), password: String(form.get('password')) } },
      {
        onSuccess: () => {
          formRef.current?.reset()
          setNotice('Changed your password. Your other sessions are signed out; this one stays.')
        },
        onError: (err) => {
          if (formRef.current) setFormErrors(serverErrors.show(formRef.current, err))
        },
      },
    )
  }

  return (
    <div className="flex max-w-lg flex-col gap-6">
      <Notice message={notice} />
      <form ref={formRef} onSubmit={submit} className="flex flex-col gap-6">
        <FormErrors title="Couldn't change the password" errors={formErrors} />
        {/* Read-only, but there, so password managers save the new password under it */}
        <TextField
          id="change-email"
          name="email"
          label="Email"
          type="email"
          autoComplete="username"
          readOnly
          defaultValue={email}
          className="bg-muted/50 dark:bg-muted/50"
          constraintMessage=""
        />
        <TextField
          id="change-current"
          name="currentPassword"
          label={labels.currentPassword}
          type="password"
          autoComplete="current-password"
          enterKeyHint="next"
          constraintMessage="Enter your current password."
          serverError={serverErrors.errors.currentPassword}
          onEdit={serverErrors.clear}
        />
        <TextField
          id="change-new"
          name="password"
          label={labels.password}
          hint="At least 15 characters. A few random words make a strong one, or let your browser suggest one. Your other sessions are signed out."
          type="password"
          autoComplete="new-password"
          minLength={15}
          enterKeyHint="done"
          constraintMessage="Enter a new password of at least 15 characters."
          serverError={serverErrors.errors.password}
          onEdit={serverErrors.clear}
        />
        {/* Not disabled while it's changed, which would drop focus: a second submit waits instead */}
        <div>
          <Button type="submit" aria-disabled={change.isPending} className="aria-disabled:opacity-50">
            {change.isPending ? 'Changing password…' : 'Change password'}
          </Button>
        </div>
      </form>
      <div ref={announcerRef} aria-live="polite" className="sr-only" />
    </div>
  )
}
