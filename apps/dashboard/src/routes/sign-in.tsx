import { useQueryClient } from '@tanstack/react-query'
import { createFileRoute, redirect, useRouter } from '@tanstack/react-router'
import { useRef, useState, type FormEvent } from 'react'
import { useSignIn } from '@/api/api.gen'
import { AuthLayout } from '@/components/auth-layout'
import { FormErrors, TextField } from '@/components/form-field'
import { Button } from '@/components/ui/button'
import { useFieldValidity } from '@/hooks/use-field-validity'
import { MAIN_CONTENT_ID } from '@/lib/landmarks'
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
  const router = useRouter()
  const queryClient = useQueryClient()
  const signIn = useSignIn()
  const formRef = useRef<HTMLFormElement>(null)
  const announcerRef = useRef<HTMLDivElement>(null)
  useFieldValidity(formRef, announcerRef)
  const [errors, setErrors] = useState<string[]>([])

  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    if (signIn.isPending) return
    setErrors([])
    const form = new FormData(e.currentTarget)
    signIn.mutate(
      { data: { email: String(form.get('email')), password: String(form.get('password')) } },
      {
        onSuccess: async () => {
          // Nothing cached before belongs to whoever is signed in now
          queryClient.clear()
          await router.navigate({ href: back ?? '/', replace: true })
          // The form is gone, so start the page signing in led to from its heading
          document.getElementById(MAIN_CONTENT_ID)?.focus()
        },
        // A wrong email or password, or too many attempts: the server says which, and when to try again
        onError: (err) => setErrors([err.message]),
      },
    )
  }

  return (
    <AuthLayout title="Sign in to Velrod">
      <form ref={formRef} onSubmit={submit} className="flex flex-col gap-5">
        <FormErrors title="Couldn't sign in" errors={errors} />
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
      <div ref={announcerRef} aria-live="polite" className="sr-only" />
    </AuthLayout>
  )
}
