import { Link, useRouteContext } from '@tanstack/react-router'
import { ChevronsUpDownIcon, KeyRoundIcon, LogOutIcon } from 'lucide-react'
import { useSignOut } from '@/api/api.gen'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { SidebarMenu, SidebarMenuButton, SidebarMenuItem } from '@/components/ui/sidebar'
import { useAllowed } from '@/hooks/use-allowed'
import { useSessionChanged } from '@/hooks/use-session-changed'
import { operateTakes } from '@/lib/session'
import { accountRoleLabels } from '@/lib/users'

// Up to two letters for a name, as the collapsed sidebar shows it: the first and last words' first letters
function initials(name: string) {
  const words = name.trim().split(/\s+/)
  const first = (word: string) => Array.from(word)[0] ?? ''
  const letters = words.length > 1 ? first(words[0]) + first(words[words.length - 1]) : Array.from(words[0]).slice(0, 2).join('')
  return letters.toUpperCase()
}

// Who is signed in, at the foot of the sidebar, with signing out
export function UserMenu() {
  const { user } = useRouteContext({ from: '/_signed-in' })
  const operate = useAllowed('operate')
  const signOut = useSignOut()
  const sessionChanged = useSessionChanged()

  // Whatever the answer, nothing cached may outlive the session, and sign-in sends anyone still signed in back
  const leave = () => signOut.mutate(undefined, { onSettled: () => sessionChanged('/sign-in') })

  return (
    <SidebarMenu>
      <SidebarMenuItem>
        <DropdownMenu>
          <DropdownMenuTrigger render={<SidebarMenuButton size="lg" className="data-popup-open:bg-sidebar-accent" />}>
            <span
              aria-hidden="true"
              className="flex size-8 shrink-0 items-center justify-center rounded-md border border-sidebar-border bg-background text-xs font-medium"
            >
              {initials(user.name)}
            </span>
            <span className="grid min-w-0 flex-1 text-start leading-tight">
              <span className="truncate font-medium">{user.name}</span>
              {/* Darkens with the button's hover and open background, which muted text is too light for */}
              <span className="truncate text-xs text-muted-foreground group-hover/menu-button:text-sidebar-accent-foreground group-data-popup-open/menu-button:text-sidebar-accent-foreground">
                {accountRoleLabels[user.role]}
              </span>
            </span>
            <ChevronsUpDownIcon aria-hidden="true" className="ms-auto text-muted-foreground" />
          </DropdownMenuTrigger>
          <DropdownMenuContent side="top" className="min-w-56">
            <DropdownMenuGroup>
              {/* In full, as the sidebar cuts long ones short */}
              <DropdownMenuLabel className="flex flex-col wrap-anywhere">
                <span className="text-foreground">{user.name}</span>
                {user.email}
              </DropdownMenuLabel>
              {operate ? null : <p className="max-w-56 px-1.5 pb-1.5 text-xs text-pretty text-muted-foreground">{operateTakes}</p>}
              <DropdownMenuItem render={<Link to="/change-password" />}>
                <KeyRoundIcon aria-hidden="true" />
                Change password
              </DropdownMenuItem>
              <DropdownMenuItem onClick={leave}>
                <LogOutIcon aria-hidden="true" />
                Sign out
              </DropdownMenuItem>
            </DropdownMenuGroup>
          </DropdownMenuContent>
        </DropdownMenu>
      </SidebarMenuItem>
    </SidebarMenu>
  )
}
