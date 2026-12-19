import { createFileRoute, redirect } from '@tanstack/react-router'
import { addTransitionType, startTransition, useState, ViewTransition, type FormEvent } from 'react'
import { useCheckSetupCode, useCreateFirstAdmin } from '@/api/api.gen'
import { ApiError } from '@/api/fetch'
import { AuthLayout } from '@/components/auth-layout'
import { FormErrors, TextField } from '@/components/form-field'
import { Stepper } from '@/components/stepper'
import { Button } from '@/components/ui/button'
import { useApiForm } from '@/hooks/use-api-form'
import { useSessionChanged } from '@/hooks/use-session-changed'
import { firstAdminNeeded, signedInSession } from '@/lib/session'

// What each field's server message continues, as in "Setup code isn't the one Velrod printed when it last started"
const codeLabels = { setupCode: 'Setup code' }
const accountLabels = { name: 'Name', email: 'Email', password: 'Password' }

const steps = [
  { id: 'code', title: 'Setup code' },
  { id: 'account', title: 'Admin account' },
] as const
type Step = (typeof steps)[number]['id']

// Each step swipes in from the way the form is going and out the other way, and moves for nothing else
const swipeIn = { forward: 'swipe-from-end', back: 'swipe-from-start', default: 'none' }
const swipeOut = { forward: 'swipe-to-start', back: 'swipe-to-end', default: 'none' }

export const Route = createFileRoute('/setup')({
  beforeLoad: async ({ context: { queryClient } }) => {
    if (await signedInSession(queryClient)) throw redirect({ to: '/' })
    // Once Velrod has an admin, everyone else is invited, and signs in
    if (!(await firstAdminNeeded(queryClient))) throw redirect({ to: '/sign-in' })
  },
  head: () => ({ meta: [{ title: 'Set up Velrod | Velrod' }] }),
  component: SetupPage,
})

// The setup code first, checked before the admin's details are asked for. Once it passes there's no going back to it,
// unless Velrod restarts in between and prints a new one.
function SetupPage() {
  const [step, setStep] = useState<Step>('code')
  // The code that passed the check, which creating the admin sends again
  const [setupCode, setSetupCode] = useState('')
  const [codeChanged, setCodeChanged] = useState(false)
  const current = steps.findIndex((s) => s.id === step)

  const go = (to: Step) =>
    startTransition(() => {
      addTransitionType(to === 'account' ? 'forward' : 'back')
      setStep(to)
    })

  return (
    <AuthLayout
      title="Set up Velrod"
      intro="No one has an account yet. Create the first, an admin, who can then invite everyone else."
    >
      <ViewTransition>
        {/* As wide as its two steps, centered under the intro, so the line between them stays short */}
        <Stepper
          steps={steps}
          current={current}
          reached={current}
          className="w-fit self-center [--step-line:--spacing(12)]"
        />
      </ViewTransition>
      {step === 'code' ? (
        <ViewTransition key="code" enter={swipeIn} exit={swipeOut}>
          <CodeStep
            codeChanged={codeChanged}
            onChecked={(code) => {
              setSetupCode(code)
              setCodeChanged(false)
              go('account')
            }}
          />
        </ViewTransition>
      ) : (
        <ViewTransition key="account" enter={swipeIn} exit={swipeOut}>
          <AccountStep
            setupCode={setupCode}
            onCodeChanged={() => {
              setCodeChanged(true)
              go('code')
            }}
          />
        </ViewTransition>
      )}
    </AuthLayout>
  )
}

function CodeStep({ codeChanged, onChecked }: { codeChanged: boolean; onChecked: (code: string) => void }) {
  const checkCode = useCheckSetupCode()
  const form = useApiForm(codeLabels)
  // Back because the code changed since it was checked, until the new one is sent
  const [restarted, setRestarted] = useState(codeChanged)

  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    if (checkCode.isPending) return
    setRestarted(false)
    form.start()
    const code = String(new FormData(e.currentTarget).get('setupCode'))
    checkCode.mutate({ data: { setupCode: code } }, { onSuccess: () => onChecked(code), onError: form.fail })
  }

  return (
    <>
      <form ref={form.formRef} aria-labelledby="setup-step-code" onSubmit={submit} className="flex flex-col gap-4">
        <h2 id="setup-step-code" className="sr-only">
          {steps[0].title}
        </h2>
        {restarted ? (
          <FormErrors
            title="Couldn't create the admin"
            errors={['Velrod restarted, so its setup code changed. Enter the new one from the API logs.']}
          />
        ) : (
          <FormErrors title="Couldn't check the setup code" errors={form.errors} />
        )}
        <TextField
          id="setup-code"
          name="setupCode"
          label={codeLabels.setupCode}
          hint="Velrod prints it in the API logs."
          autoComplete="off"
          spellCheck={false}
          autoCapitalize="characters"
          enterKeyHint="next"
          // Coming back for the new code; on first opening, the page starts from its title
          autoFocus={codeChanged}
          className="font-mono"
          constraintMessage="Enter the setup code from the API logs."
          {...form.field('setupCode')}
        />
        {/* Not disabled while it's checked, which would drop focus: a second submit waits instead */}
        <Button
          type="submit"
          size="lg"
          aria-disabled={checkCode.isPending}
          className="aria-disabled:opacity-50 pointer-coarse:h-12"
        >
          {checkCode.isPending ? 'Checking code…' : 'Continue'}
        </Button>
      </form>
      <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
    </>
  )
}

function AccountStep({ setupCode, onCodeChanged }: { setupCode: string; onCodeChanged: () => void }) {
  const createAdmin = useCreateFirstAdmin()
  const form = useApiForm(accountLabels)
  const sessionChanged = useSessionChanged()

  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    if (createAdmin.isPending) return
    form.start()
    const values = new FormData(e.currentTarget)
    const field = (name: keyof typeof accountLabels) => String(values.get(name))
    createAdmin.mutate(
      { data: { setupCode, name: field('name'), email: field('email'), password: field('password') } },
      {
        // Creating the admin signs them in
        onSuccess: () => sessionChanged('/', { replace: true }),
        // The code passed the check, so a wrong one now means Velrod restarted and printed a new one
        onError: (err) => (err instanceof ApiError && err.status === 403 ? onCodeChanged() : form.fail(err)),
      },
    )
  }

  return (
    <>
      <form ref={form.formRef} aria-labelledby="setup-step-account" onSubmit={submit} className="flex flex-col gap-4">
        <h2 id="setup-step-account" className="sr-only">
          {steps[1].title}
        </h2>
        <FormErrors title="Couldn't create the admin" errors={form.errors} />
        <TextField
          id="setup-name"
          name="name"
          label={accountLabels.name}
          autoComplete="name"
          maxLength={100}
          enterKeyHint="next"
          // The step opens where the typing starts
          autoFocus
          constraintMessage="Enter your name, as Velrod shows it to others."
          {...form.field('name')}
        />
        <TextField
          id="setup-email"
          name="email"
          label={accountLabels.email}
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
          label={accountLabels.password}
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
    </>
  )
}
