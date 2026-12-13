import { useQueryClient } from '@tanstack/react-query'
import { createFileRoute, useRouter } from '@tanstack/react-router'
import { useRef, useState, type FormEvent } from 'react'
import { findPasswordReset, useResetPassword, type PasswordReset } from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { AuthLayout } from '@/components/auth-layout'
import { FormErrors, TextField } from '@/components/form-field'
import { LinkEnded } from '@/components/link-ended'
import { LoadError } from '@/components/load-error'
import { Button } from '@/components/ui/button'
import { useFieldValidity } from '@/hooks/use-field-validity'
import { useOpenedLink } from '@/hooks/use-opened-link'
import { useServerErrors } from '@/hooks/use-server-errors'
import { MAIN_CONTENT_ID } from '@/lib/landmarks'

// What each field's server message continues, as in "New password must have at least 15 characters"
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
  const router = useRouter()
  const queryClient = useQueryClient()
  const resetPassword = useResetPassword()
  const formRef = useRef<HTMLFormElement>(null)
  const announcerRef = useRef<HTMLDivElement>(null)
  useFieldValidity(formRef, announcerRef)
  const serverErrors = useServerErrors(labels)
  const [formErrors, setFormErrors] = useState<string[]>([])

  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    if (resetPassword.isPending) return
    setFormErrors([])
    const form = new FormData(e.currentTarget)
    resetPassword.mutate(
      { data: { token, password: String(form.get('password')) } },
      {
        // Setting it signs them in, in place of anyone the browser was signed in as
        onSuccess: async () => {
          queryClient.clear()
          // Replacing this entry takes the link out of the browser's back button
          await router.navigate({ to: '/', replace: true })
          document.getElementById(MAIN_CONTENT_ID)?.focus()
        },
        onError: (err) => {
          if (formRef.current) setFormErrors(serverErrors.show(formRef.current, err))
        },
      },
    )
  }

  return (
    <AuthLayout
      title="Set a new password"
      intro={`For ${reset.user.name}. Setting it signs you out everywhere else, and in here.`}
    >
      <form ref={formRef} onSubmit={submit} className="flex flex-col gap-5">
        <FormErrors title="Couldn't set the password" errors={formErrors} />
        {/* Read-only, but there, so password managers save the password under it */}
        <TextField
          id="reset-email"
          name="email"
          label="Email"
          type="email"
          autoComplete="username"
          readOnly
          defaultValue={reset.user.email}
          className="bg-muted/50 dark:bg-muted/50"
          constraintMessage=""
        />
        <TextField
          id="reset-password"
          name="password"
          label={labels.password}
          hint="At least 15 characters. A few random words make a strong one, or let your browser suggest one."
          type="password"
          autoComplete="new-password"
          minLength={15}
          enterKeyHint="done"
          constraintMessage="Enter a password of at least 15 characters."
          serverError={serverErrors.errors.password}
          onEdit={serverErrors.clear}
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
      <div ref={announcerRef} aria-live="polite" className="sr-only" />
    </AuthLayout>
  )
}
