import type { CSSProperties } from 'react'
import { Link, Outlet, createFileRoute, isNotFound, redirect, useMatches } from '@tanstack/react-router'
import { AppSidebar } from '@/components/app-sidebar'
import { VelrodLogo } from '@/components/velrod-logo'
import { ColorSchemeToggle } from '@/components/color-scheme-toggle'
import { NotFound } from '@/components/not-found'
import { PageBody } from '@/components/page-body'
import { SidebarInset, SidebarProvider, SidebarTrigger } from '@/components/ui/sidebar'
import { TooltipProvider } from '@/components/ui/tooltip'
import { useAllowed } from '@/hooks/use-allowed'
import { MAIN_CONTENT_ID } from '@/lib/landmarks'
import { signedInSession } from '@/lib/session'
import { cn } from '@/lib/utils'
import { textLink } from '@/lib/styles'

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

// What a route's loader may say of its page: its name, when the name is data, and the cluster it's in
type PageData = { title?: string; cluster?: { id: string; name: string } } | undefined

// A route names its page in staticData.title, or in its loader's title, with the cluster it's in when its loader says;
// the deepest wins
function usePageName() {
  const title = useMatches({
    select: (matches) => {
      // A loader's notFound() ends up as the error of the route that shows it, which here is this layout
      if (matches.some((match) => match.status === 'notFound' || isNotFound(match.error))) return 'Page not found'
      const titleOf = (match: (typeof matches)[number]) => match.staticData.title ?? (match.loaderData as PageData)?.title
      return matches.map(titleOf).findLast(Boolean) ?? 'Velrod'
    },
  })
  const cluster = useMatches({
    select: (matches) =>
      matches.some((match) => match.status === 'notFound' || isNotFound(match.error))
        ? undefined
        : matches.map((match) => (match.loaderData as PageData)?.cluster).findLast(Boolean),
  })
  return { title, cluster }
}

// What the page asks of the layout: to fill the panel, or to take the window as a workspace. A filling page keeps the
// layout for its error screen, which pads itself, so it lays out the same whether loading or rendering failed. Not
// found is this layout's screen, so that one is padded here.
function usePageLayout() {
  return useMatches({
    select: (matches) => {
      const page = matches.some((match) => match.status === 'notFound' || isNotFound(match.error)) ? undefined : matches.at(-1)
      return { fill: !!page?.staticData.fill, workspace: !!page && matches.some((match) => match.staticData.workspace) }
    },
  })
}

function SignedInLayout() {
  const { title, cluster } = usePageName()
  const { fill, workspace } = usePageLayout()
  const operate = useAllowed('operate')

  if (workspace) {
    return (
      <TooltipProvider>
        <div className="flex h-dvh flex-col">
          <TopBar title={title} viewOnly={!operate} workspace />
          <main className="flex min-h-0 flex-1">
            <Outlet />
          </main>
        </div>
      </TooltipProvider>
    )
  }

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
            <TopBar title={title} cluster={cluster} viewOnly={!operate} />
              {fill ? (
                // Its padding at the top keeps what gets focus clear of a page's tabs, which stick there
                <div className="flex min-h-0 flex-1 scroll-pt-10 flex-col overflow-y-auto">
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

// The bar over every page: its name, which the skip link moves focus to, and what the page offers. In a workspace the
// name follows Velrod's logo and Projects, the way back out, since there's no sidebar.
function TopBar({
  title,
  cluster,
  viewOnly,
  workspace = false,
}: {
  title: string
  cluster?: { id: string; name: string }
  viewOnly: boolean
  workspace?: boolean
}) {
  // A banner of its own in a workspace, which has no sidebar around it; inside the page's main otherwise
  const Bar = workspace ? 'header' : 'div'
  return (
    <Bar className="flex min-h-11 shrink-0 items-center gap-2 border-b px-4 py-1.5">
      {workspace ? (
        <nav aria-label="Breadcrumbs" className="flex min-w-0 items-center gap-2 text-[0.9375rem]">
          <Link to="/" className={cn(textLink(), 'flex shrink-0 items-center')}>
            <VelrodLogo className="size-5" />
            <span className="sr-only">Velrod home</span>
          </Link>
          <span aria-hidden="true" className="text-muted-foreground">
            /
          </span>
          <Link to="/projects" className={cn(textLink(), 'shrink-0 text-muted-foreground hover:text-foreground')}>
            Projects
          </Link>
          <span aria-hidden="true" className="text-muted-foreground">
            /
          </span>
        </nav>
      ) : (
        // On phones the sidebar is a drawer, so its toggle lives here
        <SidebarTrigger className="-ms-1.5 md:hidden" />
      )}
      {/* Focusable from script: the skip link and closing dialogs move focus here */}
      <h1 id={MAIN_CONTENT_ID} tabIndex={-1} className="min-w-0 text-[0.9375rem] font-medium wrap-anywhere">
        {title}
        {cluster ? (
          <span className="font-normal text-muted-foreground">
            {' '}
            in{' '}
            <Link to="/clusters/$clusterId" params={{ clusterId: cluster.id }} className={cn(textLink(), 'hover:text-foreground')}>
              {cluster.name}
            </Link>
          </span>
        ) : null}
      </h1>
      {/* Every page shows a viewer no action they can't take; this says why there are none */}
      {viewOnly ? <span className="shrink-0 rounded-md border px-1.5 py-0.5 text-xs text-muted-foreground">View only</span> : null}
      <ColorSchemeToggle className="ms-auto -me-1.5" />
    </Bar>
  )
}
