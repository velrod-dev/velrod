import { useQueryClient } from '@tanstack/react-query'
import { useRouter } from '@tanstack/react-router'
import { KeyRoundIcon, Trash2Icon, UserCogIcon } from 'lucide-react'
import { useEffect, useId, useRef, useState, type Ref } from 'react'
import {
  getGetSessionQueryKey,
  getListInvitesQueryKey,
  getListUsersQueryKey,
  useCreatePasswordReset,
  useDeleteUser,
  useUpdateUser,
  type CreatedPasswordReset,
  type Role,
  type User,
} from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { ChoiceGroup } from '@/components/choice-group'
import { ConfirmDialog, modalClass, type ConfirmDialogHandle } from '@/components/confirm-dialog'
import { OneTimeLink } from '@/components/one-time-link'
import { RowMenu } from '@/components/row-menu'
import { Button } from '@/components/ui/button'
import { useFieldValidity } from '@/hooks/use-field-validity'
import { MAIN_CONTENT_ID } from '@/lib/landmarks'
import { oneTimeLink, roleChoices, roleInSentence } from '@/lib/users'

// What the page says once a change is made
export type PersonHandlers = { onChanged: (message: string) => void }

// The row's menu button can go with the change, so focus goes to the page's heading, above the notice
const focusHeading = () => document.getElementById(MAIN_CONTENT_ID)?.focus()

/** A person's actions on the users page: change their role, or remove them. self is whether it's whoever is signed in. */
export function PersonMenu({ user, self, onChanged }: { user: User; self: boolean } & PersonHandlers) {
  const roleRef = useRef<ConfirmDialogHandle>(null)
  const resetRef = useRef<ConfirmDialogHandle>(null)
  const removeRef = useRef<ConfirmDialogHandle>(null)
  return (
    <>
      <RowMenu
        name={user.name}
        items={[
          {
            label: (
              <>
                <UserCogIcon aria-hidden="true" />
                Change role…
              </>
            ),
            dialogRef: roleRef,
          },
          // Their own password they change from the user menu, with the current one
          ...(self
            ? []
            : [
                {
                  label: (
                    <>
                      <KeyRoundIcon aria-hidden="true" />
                      Make reset link…
                    </>
                  ),
                  dialogRef: resetRef,
                },
              ]),
          {
            label: (
              <>
                <Trash2Icon aria-hidden="true" />
                Remove…
              </>
            ),
            dialogRef: removeRef,
            destructive: true,
          },
        ]}
      />
      <ChangeRole ref={roleRef} user={user} self={self} onChanged={onChanged} />
      {self ? null : <MakeResetLink ref={resetRef} user={user} />}
      <RemovePerson ref={removeRef} user={user} self={self} onChanged={onChanged} />
    </>
  )
}

// After changing their own role or account, the signed-in person's session says something else: read it again, so
// every page follows, and this one sends someone who's no longer an admin away
function useSelfChanged() {
  const queryClient = useQueryClient()
  const router = useRouter()
  return async () => {
    queryClient.removeQueries({ queryKey: getGetSessionQueryKey() })
    await router.invalidate()
    focusHeading()
  }
}

function ChangeRole({
  ref,
  user,
  self,
  onChanged,
}: { ref: Ref<ConfirmDialogHandle>; user: User; self: boolean } & PersonHandlers) {
  const queryClient = useQueryClient()
  const update = useUpdateUser()
  const selfChanged = useSelfChanged()
  const [error, setError] = useState<string>()
  const formRef = useRef<HTMLFormElement>(null)
  const announcerRef = useRef<HTMLDivElement>(null)
  useFieldValidity(formRef, announcerRef)
  const closeRef = useRef<() => void>(undefined)
  const id = useId()

  const submit = (role: Role) => {
    setError(undefined)
    update.mutate(
      { userId: user.id, data: { role } },
      {
        onSuccess: async () => {
          closeRef.current?.()
          // Their own role changes what they may see, this page included, so the session is read first
          if (self) return selfChanged()
          // Stopping being an admin withdraws their invitations
          void queryClient.invalidateQueries({ queryKey: getListUsersQueryKey() })
          void queryClient.invalidateQueries({ queryKey: getListInvitesQueryKey() })
          onChanged(`${user.name} is now ${roleInSentence[role]}.`)
          focusHeading()
        },
        onError: (err) => setError(err.problem?.detail ?? err.message),
      },
    )
  }

  return (
    <ConfirmDialog
      ref={ref}
      title={self ? 'Change your role' : `Change ${user.name}'s role`}
      intro={
        self
          ? "Without the admin role you won't see this page, and only another admin can give it back."
          : `${user.name} gets the new role from their next step in Velrod, without signing in again.`
      }
      confirm="Change role"
      pendingLabel="Changing…"
      pending={update.isPending}
      error={error}
      errorTitle={self ? "Velrod didn't change your role." : `Velrod didn't change ${user.name}'s role.`}
      onOpen={() => {
        setError(undefined)
        formRef.current?.reset()
      }}
      onConfirm={(close) => {
        closeRef.current = close
        formRef.current?.requestSubmit()
      }}
    >
      <form
        ref={formRef}
        onSubmit={(e) => {
          e.preventDefault()
          submit(new FormData(e.currentTarget).get('role') as Role)
        }}
      >
        <ChoiceGroup
          id={id}
          name="role"
          legend="Role"
          hint={user.role === 'admin' ? 'An admin who stops being one has their open invitations withdrawn.' : undefined}
          choices={roleChoices}
          defaultValue={user.role}
          required
          constraintMessage="Choose a role."
        />
      </form>
      <div ref={announcerRef} aria-live="polite" className="sr-only" />
    </ConfirmDialog>
  )
}

function RemovePerson({
  ref,
  user,
  self,
  onChanged,
}: { ref: Ref<ConfirmDialogHandle>; user: User; self: boolean } & PersonHandlers) {
  const queryClient = useQueryClient()
  const router = useRouter()
  const remove = useDeleteUser()
  const [error, setError] = useState<string>()

  return (
    <ConfirmDialog
      ref={ref}
      title={self ? 'Remove your account?' : `Remove ${user.name}?`}
      intro={
        self
          ? "You're signed out at once, and can't sign in again unless an admin invites you."
          : `${user.name} is signed out at once, and can't sign in again unless an admin invites them.`
      }
      confirm={self ? 'Remove my account' : `Remove ${user.name}`}
      pendingLabel="Removing…"
      destructive
      pending={remove.isPending}
      error={error}
      errorTitle={self ? "Velrod didn't remove your account." : `Velrod didn't remove ${user.name}.`}
      onOpen={() => setError(undefined)}
      onConfirm={(close) => {
        setError(undefined)
        remove.mutate(
          { userId: user.id },
          {
            onSuccess: async () => {
              close()
              if (self) {
                // Their session went with the account
                queryClient.clear()
                await router.navigate({ to: '/sign-in' })
                focusHeading()
                return
              }
              void queryClient.invalidateQueries({ queryKey: getListUsersQueryKey() })
              void queryClient.invalidateQueries({ queryKey: getListInvitesQueryKey() })
              onChanged(`Removed ${user.name}.`)
              focusHeading()
            },
            onError: (err) => setError(err.problem?.detail ?? err.message),
          },
        )
      }}
    >
      <p>Invitations {self ? 'you' : 'they'} made are withdrawn. Clusters and nodes stay as they are.</p>
    </ConfirmDialog>
  )
}

const endsFormat = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' })

// Asks first, then shows the link once, in a dialog of its own: Velrod keeps only its hash
function MakeResetLink({ ref, user }: { ref: Ref<ConfirmDialogHandle>; user: User }) {
  const make = useCreatePasswordReset()
  const [error, setError] = useState<string>()
  const [created, setCreated] = useState<CreatedPasswordReset>()
  const linkRef = useRef<HTMLDialogElement>(null)
  const copyRef = useRef<HTMLButtonElement>(null)
  const titleId = useId()
  // Opens once the link is in it, on copying it, the one thing left to do
  useEffect(() => {
    if (!created) return
    linkRef.current?.showModal()
    copyRef.current?.focus()
  }, [created])

  return (
    <>
      <ConfirmDialog
        ref={ref}
        title={`Make a password reset link for ${user.name}?`}
        intro={`Whoever opens it can set a new password on ${user.name}'s account, once, within 24 hours, which signs them out everywhere. Making another replaces it.`}
        confirm="Make reset link"
        pendingLabel="Making…"
        pending={make.isPending}
        error={error}
        errorTitle={`Velrod didn't make a reset link for ${user.name}.`}
        onOpen={() => setError(undefined)}
        onConfirm={(close) => {
          setError(undefined)
          make.mutate(
            { userId: user.id },
            {
              onSuccess: (res) => {
                close()
                setCreated(successData(res))
              },
              onError: (err) => setError(err.problem?.detail ?? err.message),
            },
          )
        }}
      />
      {/* Esc closes it, but not a click beside it, which would lose a link that can't be shown again by accident */}
      <dialog ref={linkRef} aria-labelledby={titleId} className={modalClass} onClose={() => setCreated(undefined)}>
        {created ? (
          <>
            <header className="flex shrink-0 flex-col gap-1 border-b px-5 py-4">
              <h1 id={titleId} className="text-base font-medium">
                Send this link to {user.name}
              </h1>
              <p className="text-muted-foreground">
                It sets a new password on their account, once, until{' '}
                <time dateTime={created.reset.expiresAt}>{endsFormat.format(new Date(created.reset.expiresAt))}</time>.
                Send it only to them, over a channel you trust.
              </p>
            </header>
            <div className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto px-5 py-4">
              <OneTimeLink
                label="Reset link"
                link={oneTimeLink('/reset', created.token)}
                again="If it's lost, make another, which replaces it."
                copyRef={copyRef}
              />
            </div>
            <footer className="flex shrink-0 justify-end border-t px-5 py-3">
              <form method="dialog">
                <Button type="submit">Done</Button>
              </form>
            </footer>
          </>
        ) : null}
      </dialog>
    </>
  )
}
