import { useQueryClient } from '@tanstack/react-query'
import { createFileRoute, redirect, useRouter } from '@tanstack/react-router'
import { useRef, useState, type FormEvent } from 'react'
import { useCreateFirstAdmin } from '@/api/api.gen'
import { AuthLayout } from '@/components/auth-layout'
import { FormErrors, TextField } from '@/components/form-field'
import { Button } from '@/components/ui/button'
import { useFieldValidity } from '@/hooks/use-field-validity'
import { useServerErrors } from '@/hooks/use-server-errors'
import { MAIN_CONTENT_ID } from '@/lib/landmarks'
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
  const router = useRouter()
  const queryClient = useQueryClient()
  const createAdmin = useCreateFirstAdmin()
  const formRef = useRef<HTMLFormElement>(null)
  const announcerRef = useRef<HTMLDivElement>(null)
  useFieldValidity(formRef, announcerRef)
  const serverErrors = useServerErrors(labels)
  const [formErrors, setFormErrors] = useState<string[]>([])

  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    if (createAdmin.isPending) return
    setFormErrors([])
    const form = new FormData(e.currentTarget)
    const field = (name: keyof typeof labels) => String(form.get(name))
    createAdmin.mutate(
      { data: { setupCode: field('setupCode'), name: field('name'), email: field('email'), password: field('password') } },
      {
        // Creating the admin signs them in
        onSuccess: async () => {
          queryClient.clear()
          await router.navigate({ to: '/', replace: true })
          // The form is gone, so start the first page from its heading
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
      title="Set up Velrod"
      intro="No one has an account yet. Create the first, an admin, who can then invite everyone else."
    >
      <form ref={formRef} onSubmit={submit} className="flex flex-col gap-5">
        <FormErrors title="Couldn't create the admin" errors={formErrors} />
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
          serverError={serverErrors.errors.setupCode}
          onEdit={serverErrors.clear}
        />
        <TextField
          id="setup-name"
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
          id="setup-email"
          name="email"
          label={labels.email}
          type="email"
          autoComplete="username"
          spellCheck={false}
          enterKeyHint="next"
          constraintMessage="Enter the email you'll sign in with, like ada@example.com."
          serverError={serverErrors.errors.email}
          onEdit={serverErrors.clear}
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
          serverError={serverErrors.errors.password}
          onEdit={serverErrors.clear}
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
      <div ref={announcerRef} aria-live="polite" className="sr-only" />
    </AuthLayout>
  )
}
