import { createFileRoute } from '@tanstack/react-router'
import { useState, type FormEvent } from 'react'
import { findInvite, useAcceptInvite, type Invite } from '@/api/api.gen'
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
import { roleInSentence } from '@/lib/users'

// What each field's server message continues, as in "Password must have at least 8 characters"
const labels = { name: 'Name', password: 'Password' }

// An invitation's link: /join#token. The token is after the #, so the browser never sends it with the page, and the
// API gets it in a request body, so it's in no URL a server or proxy logs.
export const Route = createFileRoute('/join')({
  head: () => ({ meta: [{ title: 'Join Velrod | Velrod' }] }),
  // Trying again resets the failed lookup, which runs again as the page comes back
  errorComponent: ({ error }) => (
    <AuthLayout title="Join Velrod">
      <LoadError title="Couldn't open the invitation." error={error} />
    </AuthLayout>
  ),
  component: JoinPage,
})

const openInvite = async (token: string) => successData(await findInvite({ token }))

function JoinPage() {
  const { token, opened } = useOpenedLink('invite', openInvite)
  if (!token) {
    return (
      <LinkEnded
        title="This link is incomplete"
        intro="Part of it is missing. Copy the whole link from your invitation, or ask an admin for a new one."
        signIn="Joined already?"
      />
    )
  }
  if (opened.isPending) return <AuthLayout title="Join Velrod" intro="Opening your invitation…" />
  if (!opened.data) {
    return (
      <LinkEnded
        title="This invitation has ended"
        intro="It was used, replaced or withdrawn, or seven days have passed since it was made. Ask an admin to invite you again."
        signIn="Joined already?"
      />
    )
  }
  return <JoinForm token={token} invite={opened.data} />
}

function JoinForm({ token, invite }: { token: string; invite: Invite }) {
  const [passwordMet, setPasswordMet] = useState(false)
  const accept = useAcceptInvite()
  const form = useApiForm(labels)
  const sessionChanged = useSessionChanged()

  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    if (accept.isPending) return
    form.start()
    const values = new FormData(e.currentTarget)
    accept.mutate(
      { data: { token, name: String(values.get('name')), password: String(values.get('password')) } },
      // Signing in, in place of anyone the browser was signed in as; replacing this entry takes the link out of the
      // browser's back button
      { onSuccess: () => sessionChanged('/', { replace: true }), onError: form.fail },
    )
  }

  return (
    <AuthLayout title="Join Velrod" intro={`${invite.invitedBy} invited you as ${roleInSentence[invite.role]}.`}>
      <form ref={form.formRef} onSubmit={submit} className="flex flex-col gap-4">
        <FormErrors title="Couldn't create your account" errors={form.errors} />
        <UsernameField id="join-email" email={invite.email} hint="What you'll sign in with, as the admin who invited you set it." />
        <TextField
          id="join-name"
          name="name"
          label={labels.name}
          autoComplete="name"
          placeholder="Ada Lovelace"
          maxLength={100}
          enterKeyHint="next"
          constraintMessage="Enter your name, as Velrod shows it to others."
          {...form.field('name')}
        />
        <TextField
          id="join-password"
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
        {/* Not disabled while it's made, which would drop focus: a second submit waits instead */}
        <Button
          type="submit"
          size="lg"
          aria-disabled={accept.isPending}
          className="aria-disabled:opacity-50 pointer-coarse:h-12"
        >
          {accept.isPending ? 'Joining…' : 'Join Velrod'}
        </Button>
      </form>
      <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
    </AuthLayout>
  )
}
