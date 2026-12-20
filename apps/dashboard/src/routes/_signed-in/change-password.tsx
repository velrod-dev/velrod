import { createFileRoute, useRouteContext } from '@tanstack/react-router'
import { useState, type FormEvent } from 'react'
import { useChangePassword } from '@/api/api.gen'
import { FormErrors, TextField, UsernameField } from '@/components/form-field'
import { Notice } from '@/components/notice'
import { Button } from '@/components/ui/button'
import { useApiForm } from '@/hooks/use-api-form'
import { minPasswordLength } from '@/lib/passwords'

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
  const form = useApiForm(labels)
  const [notice, setNotice] = useState('')

  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    if (change.isPending) return
    form.start()
    setNotice('')
    const values = new FormData(e.currentTarget)
    change.mutate(
      { data: { currentPassword: String(values.get('currentPassword')), password: String(values.get('password')) } },
      {
        onSuccess: () => {
          form.formRef.current?.reset()
          setNotice('Changed your password. Your other sessions are signed out; this one stays.')
        },
        onError: form.fail,
      },
    )
  }

  return (
    <div className="flex max-w-lg flex-col gap-6">
      <Notice message={notice} />
      <form ref={form.formRef} onSubmit={submit} className="flex flex-col gap-6">
        <FormErrors title="Couldn't change the password" errors={form.errors} />
        <UsernameField id="change-email" email={email} />
        <TextField
          id="change-current"
          name="currentPassword"
          label={labels.currentPassword}
          type="password"
          autoComplete="current-password"
          enterKeyHint="next"
          constraintMessage="Enter your current password."
          {...form.field('currentPassword')}
        />
        <TextField
          id="change-new"
          name="password"
          label={labels.password}
          hint={`At least ${minPasswordLength} characters. A few random words make a strong one, or let your browser suggest one. Your other sessions are signed out.`}
          type="password"
          autoComplete="new-password"
          minLength={minPasswordLength}
          enterKeyHint="done"
          constraintMessage={`Enter a new password of at least ${minPasswordLength} characters.`}
          {...form.field('password')}
        />
        {/* Not disabled while it's changed, which would drop focus: a second submit waits instead */}
        <div>
          <Button type="submit" aria-disabled={change.isPending} className="aria-disabled:opacity-50">
            {change.isPending ? 'Changing password…' : 'Change password'}
          </Button>
        </div>
      </form>
      <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
    </div>
  )
}
