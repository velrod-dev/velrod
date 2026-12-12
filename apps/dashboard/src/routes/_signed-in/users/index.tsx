import { useQueryClient } from '@tanstack/react-query'
import { Link, createFileRoute, useRouteContext } from '@tanstack/react-router'
import { UserPlusIcon } from 'lucide-react'
import { useState } from 'react'
import {
  getListInvitesQueryKey,
  getListInvitesSuspenseQueryOptions,
  getListUsersSuspenseQueryOptions,
  useListInvitesSuspense,
  useListUsersSuspense,
  useWithdrawInvite,
  type Invite,
  type User,
} from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { ConfirmDialog } from '@/components/confirm-dialog'
import {
  DataTable,
  DataTableBody,
  DataTableCell,
  DataTableHeader,
  DataTableRow,
  DataTableRowHeader,
} from '@/components/data-table'
import { LoadError } from '@/components/load-error'
import { Notice } from '@/components/notice'
import { PersonMenu } from '@/components/person-menu'
import { buttonVariants } from '@/components/ui/button'
import { TableHead, TableRow } from '@/components/ui/table'
import { MAIN_CONTENT_ID } from '@/lib/landmarks'
import { requirePermission, roleLabels } from '@/lib/session'

export const Route = createFileRoute('/_signed-in/users/')({
  staticData: { title: 'Users' },
  head: () => ({ meta: [{ title: 'Users | Velrod' }] }),
  beforeLoad: ({ context }) => requirePermission(context.permissions, 'administer', '/clusters'),
  loader: ({ context }) =>
    Promise.all([
      context.queryClient.query({ ...getListUsersSuspenseQueryOptions(), staleTime: 'static' }),
      context.queryClient.query({ ...getListInvitesSuspenseQueryOptions(), staleTime: 'static' }),
    ]),
  errorComponent: ({ error }) => <LoadError title="Couldn't load the users." error={error} />,
  component: UsersPage,
})

// Names and emails can be long: they wrap anywhere, where table cells otherwise keep to one line
const wraps = 'whitespace-normal wrap-anywhere'

const joinedFormat = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium' })
const endsFormat = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' })

function UsersPage() {
  const { data: people } = useListUsersSuspense({ query: { select: (res) => successData(res).items } })
  const { data: invites } = useListInvitesSuspense({ query: { select: (res) => successData(res).items } })
  const [notice, setNotice] = useState('')

  return (
    <div className="flex flex-col gap-8">
      <Notice message={notice} />
      <People people={people} onChanged={setNotice} />
      <Invites invites={invites} onChanged={setNotice} />
    </div>
  )
}

function SectionHeading({ id, title, description }: { id: string; title: string; description: string }) {
  return (
    <div className="flex min-w-0 flex-col gap-0.5">
      <h2 id={id} className="text-sm font-medium">
        {title}
      </h2>
      <p className="text-sm text-muted-foreground">{description}</p>
    </div>
  )
}

function People({ people, onChanged }: { people: User[]; onChanged: (message: string) => void }) {
  const selfId = useRouteContext({ from: '/_signed-in', select: (context) => context.user.id })
  return (
    <section aria-labelledby="accounts" className="flex flex-col gap-3">
      <div className="flex flex-wrap items-end gap-x-4 gap-y-2">
        <SectionHeading id="accounts" title="Accounts" description="Everyone who can sign in, and what their role lets them do." />
        <Link to="/users/invite" className={buttonVariants({ className: 'ms-auto' })}>
          <UserPlusIcon aria-hidden="true" />
          Invite someone
        </Link>
      </div>
      {/* Set widths, so the columns line up with the invitations' below */}
      <DataTable caption="Accounts">
        <DataTableHeader>
          <TableRow>
            <TableHead scope="col" className="w-[26%] px-4">Name</TableHead>
            <TableHead scope="col" className="w-[30%]">Email</TableHead>
            <TableHead scope="col" className="w-[14%]">Role</TableHead>
            <TableHead scope="col">Joined</TableHead>
            <TableHead scope="col" className="w-16 px-4">
              <span className="sr-only">Actions</span>
            </TableHead>
          </TableRow>
        </DataTableHeader>
        <DataTableBody>
          {people.map((user) => (
            <DataTableRow key={user.id}>
              <DataTableRowHeader className={wraps}>
                {user.name}
                {user.id === selfId ? <span className="font-normal text-muted-foreground"> (you)</span> : null}
              </DataTableRowHeader>
              <DataTableCell label="Email" className={wraps}>
                {user.email}
              </DataTableCell>
              <DataTableCell label="Role">{roleLabels[user.role]}</DataTableCell>
              <DataTableCell label="Joined">
                <time dateTime={user.createdAt}>{joinedFormat.format(new Date(user.createdAt))}</time>
              </DataTableCell>
              <DataTableCell label="Actions" className="px-4 py-1 text-end @max-xl:py-1">
                <PersonMenu user={user} self={user.id === selfId} onChanged={onChanged} />
              </DataTableCell>
            </DataTableRow>
          ))}
        </DataTableBody>
      </DataTable>
    </section>
  )
}

function Invites({ invites, onChanged }: { invites: Invite[]; onChanged: (message: string) => void }) {
  return (
    <section aria-labelledby="invites" className="flex flex-col gap-3">
      <SectionHeading
        id="invites"
        title="Open invitations"
        description="Each link works once, for seven days. Joining, withdrawing or inviting the same email again ends it."
      />
      {invites.length === 0 ? (
        <p className="text-sm text-muted-foreground">No open invitations.</p>
      ) : (
        <DataTable caption="Open invitations">
          <DataTableHeader>
            <TableRow>
              <TableHead scope="col" className="w-[26%] px-4">Email</TableHead>
              <TableHead scope="col" className="w-[30%]">Invited by</TableHead>
              <TableHead scope="col" className="w-[14%]">Role</TableHead>
              <TableHead scope="col">Link works until</TableHead>
              <TableHead scope="col" className="w-16 px-4">
                <span className="sr-only">Actions</span>
              </TableHead>
            </TableRow>
          </DataTableHeader>
          <DataTableBody>
            {invites.map((invite) => (
              <DataTableRow key={invite.id}>
                <DataTableRowHeader className={wraps}>{invite.email}</DataTableRowHeader>
                <DataTableCell label="Invited by" className={wraps}>
                  {invite.invitedBy}
                </DataTableCell>
                <DataTableCell label="Role">{roleLabels[invite.role]}</DataTableCell>
                <DataTableCell label="Link works until">
                  <time dateTime={invite.expiresAt}>{endsFormat.format(new Date(invite.expiresAt))}</time>
                </DataTableCell>
                <DataTableCell label="Actions" className="px-4 py-1 text-end @max-xl:py-1">
                  <WithdrawInvite invite={invite} onChanged={onChanged} />
                </DataTableCell>
              </DataTableRow>
            ))}
          </DataTableBody>
        </DataTable>
      )}
    </section>
  )
}

function WithdrawInvite({ invite, onChanged }: { invite: Invite; onChanged: (message: string) => void }) {
  const queryClient = useQueryClient()
  const withdraw = useWithdrawInvite()
  const [error, setError] = useState<string>()
  return (
    <ConfirmDialog
      label={
        <>
          Withdraw<span className="sr-only"> the invitation for {invite.email}</span>
        </>
      }
      title={`Withdraw the invitation for ${invite.email}?`}
      intro="Its link stops working. You can invite them again, with a new link."
      confirm="Withdraw invitation"
      pendingLabel="Withdrawing…"
      destructive
      pending={withdraw.isPending}
      error={error}
      errorTitle="Velrod didn't withdraw the invitation."
      onOpen={() => setError(undefined)}
      onConfirm={(close) => {
        setError(undefined)
        withdraw.mutate(
          { inviteId: invite.id },
          {
            onSuccess: () => {
              close()
              void queryClient.invalidateQueries({ queryKey: getListInvitesQueryKey() })
              onChanged(`Withdrew the invitation for ${invite.email}.`)
              // Its row goes, with the button that had focus
              document.getElementById(MAIN_CONTENT_ID)?.focus()
            },
            onError: (err) => setError(err.problem?.detail ?? err.message),
          },
        )
      }}
    />
  )
}
