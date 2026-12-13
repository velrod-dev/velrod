import { createFileRoute, redirect } from '@tanstack/react-router'
import type { FormEvent } from 'react'
import { useCreateFirstAdmin } from '@/api/api.gen'
import { AuthLayout } from '@/components/auth-layout'
import { FormErrors, TextField } from '@/components/form-field'
import { Button } from '@/components/ui/button'
import { useApiForm } from '@/hooks/use-api-form'
import { useSessionChanged } from '@/hooks/use-session-changed'
import { firstAdminNeeded, signedInSession } from '@/lib/session'

// What each field's server message continues, as in "Setup code isn't the one in Velrod's log"
const labels = { setupCode: 'Setup code', name: 'Name', email: 'Email', password: 'Password' }

export const Route = createFileRoute('/setup')({
  beforeLoad: async ({ context: { queryClient } }) => {
    if (await signedInSession(queryClient)) throw redirect({ to: '/' })
    // Once Velrod has an admin, everyone else is invited, and signs in
    if (!(await firstAdminNeeded(queryClient))) throw redirect({ to: '/sign-in' })
  },
  head: () => ({ meta: [{ title: 'Set up Velrod | Velrod' }] }),
  component: SetupPage,
})

function SetupPage() {
  const createAdmin = useCreateFirstAdmin()
  const form = useApiForm(labels)
  const sessionChanged = useSessionChanged()

  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    if (createAdmin.isPending) return
    form.start()
    const values = new FormData(e.currentTarget)
    const field = (name: keyof typeof labels) => String(values.get(name))
    createAdmin.mutate(
      { data: { setupCode: field('setupCode'), name: field('name'), email: field('email'), password: field('password') } },
      // Creating the admin signs them in
      { onSuccess: () => sessionChanged('/', { replace: true }), onError: form.fail },
    )
  }

  return (
    <AuthLayout
      title="Set up Velrod"
      intro="No one has an account yet. Create the first, an admin, who can then invite everyone else."
    >
      <form ref={form.formRef} onSubmit={submit} className="flex flex-col gap-5">
        <FormErrors title="Couldn't create the admin" errors={form.errors} />
        <TextField
          id="setup-code"
          name="setupCode"
          label={labels.setupCode}
          hint={
            <>
              Velrod prints it in its log each time it starts without an admin. On the server, run{' '}
              <code className="font-mono text-foreground">docker compose logs api</code> to see it.
            </>
          }
          autoComplete="off"
          spellCheck={false}
          autoCapitalize="characters"
          enterKeyHint="next"
          className="font-mono"
          constraintMessage="Enter the setup code from Velrod's log."
          {...form.field('setupCode')}
        />
        <TextField
          id="setup-name"
          name="name"
          label={labels.name}
          autoComplete="name"
          maxLength={100}
          enterKeyHint="next"
          constraintMessage="Enter your name, as Velrod shows it to others."
          {...form.field('name')}
        />
        <TextField
          id="setup-email"
          name="email"
          label={labels.email}
          type="email"
          autoComplete="username"
          spellCheck={false}
          enterKeyHint="next"
          constraintMessage="Enter the email you'll sign in with, like ada@example.com."
          {...form.field('email')}
        />
        <TextField
          id="setup-password"
          name="password"
          label={labels.password}
          hint="At least 15 characters. A few random words make a strong one, or let your browser suggest one."
          type="password"
          autoComplete="new-password"
          minLength={15}
          enterKeyHint="done"
          constraintMessage="Enter a password of at least 15 characters."
          {...form.field('password')}
        />
        {/* Not disabled while it's created, which would drop focus: a second submit waits instead */}
        <Button
          type="submit"
          size="lg"
          aria-disabled={createAdmin.isPending}
          className="aria-disabled:opacity-50 pointer-coarse:h-12"
        >
          {createAdmin.isPending ? 'Creating admin…' : 'Create admin'}
        </Button>
      </form>
      <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
    </AuthLayout>
  )
}
