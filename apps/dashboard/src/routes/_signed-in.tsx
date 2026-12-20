import { useState, type CSSProperties } from 'react'
import { Link, Outlet, createFileRoute, isNotFound, redirect, useMatches } from '@tanstack/react-router'
import { AppSidebar } from '@/components/app-sidebar'
import { ColorSchemeToggle } from '@/components/color-scheme-toggle'
import { PageBody } from '@/components/page-body'
import { PauseToggle } from '@/components/pause-toggle'
import { buttonVariants } from '@/components/ui/button'
import { SidebarInset, SidebarProvider, SidebarTrigger } from '@/components/ui/sidebar'
import { TooltipProvider } from '@/components/ui/tooltip'
import { useAllowed } from '@/hooks/use-allowed'
import { MAIN_CONTENT_ID } from '@/lib/landmarks'
import { PausedContext } from '@/lib/metrics'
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

// What the page asks of the layout: to fill the panel, and, naming its path, to offer pausing its updates. A filling
// page keeps the layout for its error screen, which pads itself, so it lays out the same whether loading or rendering
// failed. Not found is this layout's screen, so that one is padded here, and has nothing to pause.
function usePageLayout() {
  return useMatches({
    select: (matches) => {
      const page = matches.some((match) => match.status === 'notFound' || isNotFound(match.error)) ? undefined : matches.at(-1)
      return { fill: !!page?.staticData.fill, livePath: page?.staticData.live ? page.pathname : undefined }
    },
  })
}

// Whether the reader paused the page: a pause holds the page it was made on, and ends once another page shows
function usePause(livePath: string | undefined) {
  const [pausedOn, setPausedOn] = useState<string>()
  if (pausedOn !== undefined && pausedOn !== livePath) setPausedOn(undefined)
  return [pausedOn !== undefined, (paused: boolean) => setPausedOn(paused ? livePath : undefined)] as const
}

function SignedInLayout() {
  const { title, cluster } = usePageName()
  const { fill, livePath } = usePageLayout()
  const [paused, setPaused] = usePause(livePath)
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
            <div className="flex min-h-11 shrink-0 items-center gap-2 border-b px-4 py-1.5">
              {/* On phones the sidebar is a drawer, so its toggle lives here */}
              <SidebarTrigger className="-ms-1.5 md:hidden" />
              {/* Focusable from script: the skip link and closing dialogs move focus here */}
              <h1 id={MAIN_CONTENT_ID} tabIndex={-1} className="min-w-0 text-[0.9375rem] font-medium wrap-anywhere">
                {title}
                {cluster ? (
                  <span className="font-normal text-muted-foreground">
                    {' '}
                    in{' '}
                    <Link
                      to="/clusters/$clusterId"
                      params={{ clusterId: cluster.id }}
                      className="rounded-sm underline-offset-4 outline-none focus-visible:outline-hidden hover:text-foreground hover:underline focus-visible:ring-3 focus-visible:ring-ring"
                    >
                      {cluster.name}
                    </Link>
                  </span>
                ) : null}
              </h1>
              {/* Every page shows a viewer no action they can't take; this says why there are none */}
              {operate ? null : (
                <span className="shrink-0 rounded-md border px-1.5 py-0.5 text-xs text-muted-foreground">View only</span>
              )}
              {livePath ? <PauseToggle paused={paused} onChange={setPaused} className="ms-auto" /> : null}
              <ColorSchemeToggle className={cn('-me-1.5', !livePath && 'ms-auto')} />
            </div>
            <PausedContext value={paused}>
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
            </PausedContext>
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
