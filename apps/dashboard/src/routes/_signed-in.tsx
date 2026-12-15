import type { CSSProperties } from 'react'
import { Link, Outlet, createFileRoute, isNotFound, redirect, useMatches } from '@tanstack/react-router'
import { AppSidebar } from '@/components/app-sidebar'
import { ColorSchemeToggle } from '@/components/color-scheme-toggle'
import { PageBody } from '@/components/page-body'
import { buttonVariants } from '@/components/ui/button'
import { SidebarInset, SidebarProvider, SidebarTrigger } from '@/components/ui/sidebar'
import { TooltipProvider } from '@/components/ui/tooltip'
import { useAllowed } from '@/hooks/use-allowed'
import { MAIN_CONTENT_ID } from '@/lib/landmarks'
import { signedInSession } from '@/lib/session'
import { cn } from '@/lib/utils'

// The sidebar saves its open state in this cookie; read it back so the choice survives reloads
const sidebarDefaultOpen = !document.cookie.split('; ').includes('sidebar_state=false')

// Every page past signing in: anyone not signed in goes to sign in, and comes back here once they have. Pages get who
// is signed in, and what they may do, from this check, so nothing on them waits on the session again, even as it ends.
export const Route = createFileRoute('/_signed-in')({
  beforeLoad: async ({ context: { queryClient }, location }) => {
    const session = await signedInSession(queryClient)
    if (!session) throw redirect({ to: '/sign-in', search: { redirect: location.href } })
    return { user: session.user, permissions: session.permissions }
  },
  component: SignedInLayout,
  notFoundComponent: NotFound,
})

// A route names its page in staticData.title, or in its loader's title when the name is data; the deepest wins
function usePageTitle() {
  return useMatches({
    select: (matches) => {
      // A loader's notFound() ends up as the error of the route that shows it, which here is this layout
      if (matches.some((match) => match.status === 'notFound' || isNotFound(match.error))) return 'Page not found'
      const titleOf = (match: (typeof matches)[number]) =>
        match.staticData.title ?? (match.loaderData as { title?: string } | undefined)?.title
      return matches.map(titleOf).findLast(Boolean) ?? 'Velrod'
    },
  })
}

// A filling page keeps the layout for its error screen, which pads itself, so it lays out the same whether loading
// or rendering failed. Not found is this layout's screen, so that one is padded here.
function useFillLayout() {
  return useMatches({
    select: (matches) =>
      !!matches.at(-1)?.staticData.fill && !matches.some((match) => match.status === 'notFound' || isNotFound(match.error)),
  })
}

function SignedInLayout() {
  const title = usePageTitle()
  const fill = useFillLayout()
  const operate = useAllowed('operate')

  return (
    <TooltipProvider>
      <SidebarProvider
        defaultOpen={sidebarDefaultOpen}
        style={{ '--sidebar-width': '13rem' } as CSSProperties}
        // A filling page gets the viewport's height to share out, rather than growing the document
        className={cn(fill && 'h-dvh')}
      >
        <AppSidebar />
        <SidebarInset className={cn('md:border md:shadow-none', fill && 'overflow-clip')}>
          <main className={cn('flex flex-1 flex-col', fill && 'min-h-0')}>
            <div className="flex h-11 shrink-0 items-center gap-2 border-b px-4">
              {/* On phones the sidebar is a drawer, so its toggle lives here */}
              <SidebarTrigger className="-ms-1.5 md:hidden" />
              {/* Focusable from script: the skip link and closing dialogs move focus here */}
              <h1 id={MAIN_CONTENT_ID} tabIndex={-1} className="truncate text-[0.9375rem] font-medium">
                {title}
              </h1>
              {/* Every page shows a viewer no action they can't take; this says why there are none */}
              {operate ? null : (
                <span className="shrink-0 rounded-md border px-1.5 py-0.5 text-xs text-muted-foreground">View only</span>
              )}
              <ColorSchemeToggle className="ms-auto -me-1.5" />
            </div>
            {fill ? (
              <div className="flex min-h-0 flex-1 flex-col overflow-y-auto">
                <Outlet />
              </div>
            ) : (
              <PageBody>
                <Outlet />
              </PageBody>
            )}
          </main>
        </SidebarInset>
      </SidebarProvider>
    </TooltipProvider>
  )
}

export function NotFound() {
  return (
    <div className="flex flex-col items-start gap-4">
      <p className="text-muted-foreground">The page you were looking for doesn't exist.</p>
      <Link to="/" className={buttonVariants()}>
        Back to the overview
      </Link>
    </div>
  )
}
