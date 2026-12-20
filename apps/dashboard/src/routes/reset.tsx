import { createFileRoute } from '@tanstack/react-router'
import { useState, type FormEvent } from 'react'
import { findPasswordReset, useResetPassword, type PasswordReset } from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { AuthLayout } from '@/components/auth-layout'
import { FormErrors, TextField, UsernameField } from '@/components/form-field'
import { LinkEnded } from '@/components/link-ended'
import { LoadError } from '@/components/load-error'
import { Button } from '@/components/ui/button'
import { useApiForm } from '@/hooks/use-api-form'
import { useOpenedLink } from '@/hooks/use-opened-link'
import { useSessionChanged } from '@/hooks/use-session-changed'
import { longEnough, minPasswordLength } from '@/lib/passwords'

// What each field's server message continues, as in "New password must have at least 8 characters"
const labels = { password: 'New password' }

// A password reset link: /reset#token, which an admin made, or the velrod CLI on the server. Like an invitation's, the
// token is after the #, and the API gets it in a request body.
export const Route = createFileRoute('/reset')({
  head: () => ({ meta: [{ title: 'Set a new password | Velrod' }] }),
  // Trying again resets the failed lookup, which runs again as the page comes back
  errorComponent: ({ error }) => (
    <AuthLayout title="Set a new password">
      <LoadError title="Couldn't open the reset link." error={error} />
    </AuthLayout>
  ),
  component: ResetPage,
})

const openReset = async (token: string) => successData(await findPasswordReset({ token }))

function ResetPage() {
  const { token, opened } = useOpenedLink('reset', openReset)
  if (!token) {
    return (
      <LinkEnded
        title="This link is incomplete"
        intro="Part of it is missing. Copy the whole link you were sent, or ask an admin for a new one."
        signIn="Remember your password?"
      />
    )
  }
  if (opened.isPending) return <AuthLayout title="Set a new password" intro="Opening your reset link…" />
  if (!opened.data) {
    return (
      <LinkEnded
        title="This reset link has ended"
        intro="It was used or replaced, the password was changed since, or 24 hours have passed since it was made. Ask an admin for a new one."
        signIn="Remember your password?"
      />
    )
  }
  return <ResetForm token={token} reset={opened.data} />
}

function ResetForm({ token, reset }: { token: string; reset: PasswordReset }) {
  const [passwordMet, setPasswordMet] = useState(false)
  const resetPassword = useResetPassword()
  const form = useApiForm(labels)
  const sessionChanged = useSessionChanged()

  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    if (resetPassword.isPending) return
    form.start()
    const values = new FormData(e.currentTarget)
    resetPassword.mutate(
      { data: { token, password: String(values.get('password')) } },
      // Signing in, in place of anyone the browser was signed in as; replacing this entry takes the link out of the
      // browser's back button
      { onSuccess: () => sessionChanged('/', { replace: true }), onError: form.fail },
    )
  }

  return (
    <AuthLayout
      title="Set a new password"
      intro={`For ${reset.user.name}. Setting it signs you out everywhere else, and signs you in here.`}
    >
      <form ref={form.formRef} onSubmit={submit} className="flex flex-col gap-4">
        <FormErrors title="Couldn't set the password" errors={form.errors} />
        <UsernameField id="reset-email" email={reset.user.email} />
        <TextField
          id="reset-password"
          name="password"
          label={labels.password}
          type="password"
          autoComplete="new-password"
          minLength={minPasswordLength}
          enterKeyHint="done"
          rule={{ text: `At least ${minPasswordLength} characters`, met: passwordMet }}
          onInput={(e) => setPasswordMet(longEnough(e.currentTarget.value))}
          constraintMessage={`Enter a password of at least ${minPasswordLength} characters.`}
          {...form.field('password')}
        />
        {/* Not disabled while it's set, which would drop focus: a second submit waits instead */}
        <Button
          type="submit"
          size="lg"
          aria-disabled={resetPassword.isPending}
          className="aria-disabled:opacity-50 pointer-coarse:h-12"
        >
          {resetPassword.isPending ? 'Setting password…' : 'Set password'}
        </Button>
      </form>
      <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
    </AuthLayout>
  )
}
