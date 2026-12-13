import { useQueryClient } from '@tanstack/react-query'
import { createFileRoute, useRouter } from '@tanstack/react-router'
import { useRef, useState, type FormEvent } from 'react'
import { findInvite, useAcceptInvite, type Invite } from '@/api/api.gen'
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
import { roleInSentence } from '@/lib/users'

// What each field's server message continues, as in "Password must have at least 15 characters"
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
  const router = useRouter()
  const queryClient = useQueryClient()
  const accept = useAcceptInvite()
  const formRef = useRef<HTMLFormElement>(null)
  const announcerRef = useRef<HTMLDivElement>(null)
  useFieldValidity(formRef, announcerRef)
  const serverErrors = useServerErrors(labels)
  const [formErrors, setFormErrors] = useState<string[]>([])

  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    if (accept.isPending) return
    setFormErrors([])
    const form = new FormData(e.currentTarget)
    accept.mutate(
      { data: { token, name: String(form.get('name')), password: String(form.get('password')) } },
      {
        // Joining signs them in, in place of anyone the browser was signed in as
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
    <AuthLayout title="Join Velrod" intro={`${invite.invitedBy} invited you as ${roleInSentence[invite.role]}.`}>
      <form ref={formRef} onSubmit={submit} className="flex flex-col gap-5">
        <FormErrors title="Couldn't create your account" errors={formErrors} />
        {/* Read-only, but there, so password managers save the password under it */}
        <TextField
          id="join-email"
          name="email"
          label="Email"
          hint="What you'll sign in with, as the admin who invited you set it."
          type="email"
          autoComplete="username"
          readOnly
          defaultValue={invite.email}
          className="bg-muted/50 dark:bg-muted/50"
          constraintMessage=""
        />
        <TextField
          id="join-name"
          name="name"
          label={labels.name}
          autoComplete="name"
          maxLength={100}
          enterKeyHint="next"
          constraintMessage="Enter your name, as Velrod shows it to others."
          serverError={serverErrors.errors.name}
          onEdit={serverErrors.clear}
        />
        <TextField
          id="join-password"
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
      <div ref={announcerRef} aria-live="polite" className="sr-only" />
    </AuthLayout>
  )
}
