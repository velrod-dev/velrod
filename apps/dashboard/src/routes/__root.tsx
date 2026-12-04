import type { CSSProperties, MouseEvent } from 'react'
import type { QueryClient } from '@tanstack/react-query'
import { ReactQueryDevtools } from '@tanstack/react-query-devtools'
import {
  HeadContent,
  Link,
  Outlet,
  createRootRouteWithContext,
  isNotFound,
  rootRouteId,
  useMatches,
} from '@tanstack/react-router'
import { TanStackRouterDevtools } from '@tanstack/react-router-devtools'
import { AppSidebar } from '@/components/app-sidebar'
import { ColorSchemeToggle } from '@/components/color-scheme-toggle'
import { PageBody } from '@/components/page-body'
import { buttonVariants } from '@/components/ui/button'
import { SidebarInset, SidebarProvider, SidebarTrigger } from '@/components/ui/sidebar'
import { TooltipProvider } from '@/components/ui/tooltip'
import { MAIN_CONTENT_ID } from '@/lib/landmarks'
import { cn } from '@/lib/utils'

interface RouterContext {
  queryClient: QueryClient
}

// The sidebar saves its open state in this cookie; read it back so the choice survives reloads
const sidebarDefaultOpen = !document.cookie.split('; ').includes('sidebar_state=false')

export const Route = createRootRouteWithContext<RouterContext>()({
  head: () => ({ meta: [{ title: 'Velrod' }] }),
  component: RootLayout,
  notFoundComponent: NotFound,
})

function skipToContent(event: MouseEvent<HTMLAnchorElement>) {
  event.preventDefault()
  document.getElementById(MAIN_CONTENT_ID)?.focus()
}

// A route names its page in staticData.title, or in its loader's title when the name is data; the deepest wins
function usePageTitle() {
  return useMatches({
    select: (matches) => {
      const leaf = matches.at(-1)
      // A loader's notFound() ends up as the error of the route that shows it, which here is the root
      const notFound = matches.some((match) => match.status === 'notFound' || isNotFound(match.error))
      if (!leaf || leaf.routeId === rootRouteId || notFound) return 'Page not found'
      const titleOf = (match: (typeof matches)[number]) =>
        match.staticData.title ?? (match.loaderData as { title?: string } | undefined)?.title
      return matches.map(titleOf).findLast(Boolean) ?? 'Velrod'
    },
  })
}

// A filling page keeps the layout for its error screen, which pads itself, so it lays out the same whether loading
// or rendering failed. Not found is the root's screen, so that one is padded here.
function useFillLayout() {
  return useMatches({
    select: (matches) =>
      !!matches.at(-1)?.staticData.fill && !matches.some((match) => match.status === 'notFound' || isNotFound(match.error)),
  })
}

function RootLayout() {
  const title = usePageTitle()
  const fill = useFillLayout()

  return (
    <>
      <HeadContent />
      <a
        href={`#${MAIN_CONTENT_ID}`}
        onClick={skipToContent}
        className="sr-only focus:not-sr-only focus:fixed focus:top-2 focus:left-2 focus:z-50 focus:rounded-md focus:bg-background focus:px-3 focus:py-2 focus:text-sm focus:shadow-md"
      >
        Skip to main content
      </a>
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
      <TanStackRouterDevtools />
      <ReactQueryDevtools />
    </>
  )
}

function NotFound() {
  return (
    <div className="flex flex-col items-start gap-4">
      <p className="text-muted-foreground">The page you were looking for doesn't exist.</p>
      <Link to="/" className={buttonVariants()}>
        Back to clusters
      </Link>
    </div>
  )
}
