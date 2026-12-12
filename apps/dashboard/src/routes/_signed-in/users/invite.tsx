import { useQueryClient } from '@tanstack/react-query'
import { Link, createFileRoute } from '@tanstack/react-router'
import { useEffect, useId, useRef, useState, type FormEvent } from 'react'
import { getListInvitesQueryKey, useCreateInvite, type CreatedInvite, type Role } from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { ChoiceGroup } from '@/components/choice-group'
import { CopyButton } from '@/components/copy-button'
import { FormErrors, TextField } from '@/components/form-field'
import { Button, buttonVariants } from '@/components/ui/button'
import { useFieldValidity } from '@/hooks/use-field-validity'
import { useServerErrors } from '@/hooks/use-server-errors'
import { requirePermission } from '@/lib/session'
import { inviteLink, roleChoices, roleInSentence } from '@/lib/users'

export const Route = createFileRoute('/_signed-in/users/invite')({
  staticData: { title: 'Invite someone' },
  head: () => ({ meta: [{ title: 'Invite someone | Velrod' }] }),
  beforeLoad: ({ context }) => requirePermission(context.permissions, 'administer', '/clusters'),
  component: InvitePage,
})

// What each field's server message continues, as in "Email already has an account"
const labels = { email: 'Email' }

const endsFormat = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' })

function InvitePage() {
  const [created, setCreated] = useState<CreatedInvite>()
  // A new form each time, so inviting someone else starts empty
  const [round, setRound] = useState(0)
  if (created) {
    return (
      <InviteLink
        created={created}
        onAnother={() => {
          setCreated(undefined)
          setRound((r) => r + 1)
        }}
      />
    )
  }
  return <InviteForm key={round} onCreated={setCreated} />
}

function InviteForm({ onCreated }: { onCreated: (created: CreatedInvite) => void }) {
  const queryClient = useQueryClient()
  const create = useCreateInvite()
  const formRef = useRef<HTMLFormElement>(null)
  const announcerRef = useRef<HTMLDivElement>(null)
  useFieldValidity(formRef, announcerRef)
  const serverErrors = useServerErrors(labels)
  const [formErrors, setFormErrors] = useState<string[]>([])
  const id = useId()

  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    if (create.isPending) return
    setFormErrors([])
    const form = new FormData(e.currentTarget)
    create.mutate(
      { data: { email: String(form.get('email')), role: form.get('role') as Role } },
      {
        onSuccess: (res) => {
          void queryClient.invalidateQueries({ queryKey: getListInvitesQueryKey() })
          onCreated(successData(res))
        },
        onError: (err) => {
          if (formRef.current) setFormErrors(serverErrors.show(formRef.current, err))
        },
      },
    )
  }

  return (
    <form ref={formRef} onSubmit={submit} className="flex max-w-lg flex-col gap-6">
      <p className="text-sm text-muted-foreground">
        Velrod sends no mail: it makes a link for you to send them. They choose their name and password when they
        open it.
      </p>
      <FormErrors title="Couldn't invite them" errors={formErrors} />
      <TextField
        id="invite-email"
        name="email"
        label={labels.email}
        hint="What they'll sign in with."
        type="email"
        // Someone else's address, so not the signed-in person's own
        autoComplete="off"
        spellCheck={false}
        constraintMessage="Enter their email, like bo@example.com."
        serverError={serverErrors.errors.email}
        onEdit={serverErrors.clear}
      />
      <ChoiceGroup
        id={id}
        name="role"
        legend="Role"
        hint="You can change it once they've joined."
        choices={roleChoices}
        required
        constraintMessage="Choose the role they'll have."
      />
      {/* Secondary first, so the primary action sits at the end of the row, as in dialogs */}
      <div className="flex flex-wrap gap-2">
        <Link to="/users" className={buttonVariants({ variant: 'outline' })}>
          Cancel
        </Link>
        {/* Not disabled while it's made, which would drop focus: a second submit waits instead */}
        <Button type="submit" aria-disabled={create.isPending} className="aria-disabled:opacity-50">
          {create.isPending ? 'Making the link…' : 'Make invitation link'}
        </Button>
      </div>
      <div ref={announcerRef} aria-live="polite" className="sr-only" />
    </form>
  )
}

// The link, shown this once: Velrod keeps only its hash
function InviteLink({ created, onAnother }: { created: CreatedInvite; onAnother: () => void }) {
  const { invite, token } = created
  const link = inviteLink(token)
  const id = useId()
  const headingRef = useRef<HTMLHeadingElement>(null)
  // The form is gone, so focus moves to what replaced it
  useEffect(() => headingRef.current?.focus(), [])

  return (
    <section aria-labelledby={`${id}-heading`} className="flex max-w-lg flex-col gap-6">
      <div className="flex flex-col gap-1.5">
        <h2 ref={headingRef} id={`${id}-heading`} tabIndex={-1} className="text-sm font-medium wrap-anywhere">
          Send this link to {invite.email}
        </h2>
        <p className="text-sm text-muted-foreground">
          Whoever opens it can join Velrod as {roleInSentence[invite.role]}, once, until{' '}
          <time dateTime={invite.expiresAt}>{endsFormat.format(new Date(invite.expiresAt))}</time>. Send it only to
          them, over a channel you trust.
        </p>
      </div>
      {/* All of it shown, wrapped, so it can be checked; a click selects it whole, for copying by hand */}
      <figure className="flex flex-col gap-2">
        <figcaption className="text-sm font-medium">Invitation link</figcaption>
        <div className="flex items-start gap-2">
          <code className="min-w-0 flex-1 rounded-lg border bg-muted/50 px-3 py-2 font-mono text-xs leading-5 break-all select-all">
            {link}
          </code>
          <CopyButton text={link}>Copy link</CopyButton>
        </div>
        <p className="text-sm text-muted-foreground">
          Velrod keeps no copy, so it can't show this link again. If it's lost, invite them again, which replaces it.
        </p>
      </figure>
      <div className="flex flex-wrap gap-2">
        <Button type="button" variant="outline" onClick={onAnother}>
          Invite someone else
        </Button>
        <Link to="/users" className={buttonVariants()}>
          Done
        </Link>
      </div>
    </section>
  )
}
