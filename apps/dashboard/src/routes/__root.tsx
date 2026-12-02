import type { MouseEvent } from 'react'
import type { QueryClient } from '@tanstack/react-query'
import { ReactQueryDevtools } from '@tanstack/react-query-devtools'
import { HeadContent, Link, Outlet, createRootRouteWithContext } from '@tanstack/react-router'
import { TanStackRouterDevtools } from '@tanstack/react-router-devtools'
import { AppSidebar } from '@/components/app-sidebar'
import { ColorSchemeToggle } from '@/components/color-scheme-toggle'
import { MAIN_CONTENT_ID, PageTitle } from '@/components/page-title'
import { buttonVariants } from '@/components/ui/button'
import { SidebarInset, SidebarProvider, SidebarTrigger } from '@/components/ui/sidebar'
import { TooltipProvider } from '@/components/ui/tooltip'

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

function RootLayout() {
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
        <SidebarProvider defaultOpen={sidebarDefaultOpen}>
          <AppSidebar />
          <SidebarInset>
            <header className="flex h-14 shrink-0 items-center gap-2 border-b px-4">
              <SidebarTrigger />
              <div className="ms-auto">
                <ColorSchemeToggle />
              </div>
            </header>
            <main className="flex-1 p-6">
              <Outlet />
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
      <PageTitle>Page not found</PageTitle>
      <p className="text-muted-foreground">The page you were looking for doesn't exist.</p>
      <Link to="/" className={buttonVariants()}>
        Back to clusters
      </Link>
    </div>
  )
}
