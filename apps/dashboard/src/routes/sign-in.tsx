import { createFileRoute, redirect } from '@tanstack/react-router'
import type { FormEvent } from 'react'
import { useSignIn } from '@/api/api.gen'
import { AuthLayout } from '@/components/auth-layout'
import { FormErrors, TextField } from '@/components/form-field'
import { Button } from '@/components/ui/button'
import { useApiForm } from '@/hooks/use-api-form'
import { useSessionChanged } from '@/hooks/use-session-changed'
import { firstAdminNeeded, safeRedirect, signedInSession } from '@/lib/session'

export const Route = createFileRoute('/sign-in')({
  // The page to go back to; anything that isn't a page on Velrod is dropped
  validateSearch: (search: Record<string, unknown>): { redirect?: string } => ({ redirect: safeRedirect(search.redirect) }),
  beforeLoad: async ({ context: { queryClient }, search }) => {
    if (await signedInSession(queryClient)) throw redirect({ href: search.redirect ?? '/' })
    // Until there's an account, there's no one to sign in as
    if (await firstAdminNeeded(queryClient)) throw redirect({ to: '/setup' })
  },
  head: () => ({ meta: [{ title: 'Sign in | Velrod' }] }),
  component: SignInPage,
})

function SignInPage() {
  const { redirect: back } = Route.useSearch()
  const signIn = useSignIn()
  const form = useApiForm({ email: 'Email', password: 'Password' })
  const sessionChanged = useSessionChanged()

  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    if (signIn.isPending) return
    form.start()
    const values = new FormData(e.currentTarget)
    signIn.mutate(
      { data: { email: String(values.get('email')), password: String(values.get('password')) } },
      {
        onSuccess: () => sessionChanged(back ?? '/', { replace: true }),
        // A wrong email or password, or too many attempts: the server says which, and when to try again
        onError: form.fail,
      },
    )
  }

  return (
    <AuthLayout title="Sign in to Velrod">
      <form ref={form.formRef} onSubmit={submit} className="flex flex-col gap-5">
        <FormErrors title="Couldn't sign in" errors={form.errors} />
        <TextField
          id="sign-in-email"
          name="email"
          label="Email"
          type="email"
          autoComplete="username"
          spellCheck={false}
          enterKeyHint="next"
          constraintMessage="Enter the email you sign in with, like ada@example.com."
        />
        <TextField
          id="sign-in-password"
          name="password"
          label="Password"
          type="password"
          autoComplete="current-password"
          enterKeyHint="done"
          constraintMessage="Enter your password."
        />
        {/* Not disabled while it signs in, which would drop focus: a second submit waits instead */}
        <Button type="submit" size="lg" aria-disabled={signIn.isPending} className="aria-disabled:opacity-50 pointer-coarse:h-12">
          {signIn.isPending ? 'Signing in…' : 'Sign in'}
        </Button>
        <p className="text-center text-sm text-balance text-muted-foreground">
          Forgot your password? Ask an admin for a reset link. As the only admin, run{' '}
          <code className="font-mono whitespace-nowrap text-foreground">/velrod users reset-password</code> in the API's container.
        </p>
      </form>
      <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
    </AuthLayout>
  )
}
