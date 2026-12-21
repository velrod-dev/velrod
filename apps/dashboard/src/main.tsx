import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { MutationCache, QueryCache, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { RouterProvider, createRouter } from '@tanstack/react-router'
import { getGetSessionQueryKey } from '@/api/api.gen'
import { ApiError } from '@/api/fetch'
import { PendingPage } from '@/components/pending-page'
import { MAIN_CONTENT_ID } from '@/lib/landmarks'
import { routeTree } from './routeTree.gen'
import './index.css'

const signedOut = (error: unknown) => error instanceof ApiError && error.status === 401
const finalAnswer = (error: unknown) =>
  error instanceof ApiError && error.status >= 400 && error.status < 500 && error.status !== 408 && error.status !== 429

// A request refused for want of a session while one was held means it ended: forget it, and run the routes' checks
// again, which send anyone signed out to sign in and bring them back after. Without one held there's nothing to
// forget, as when those checks find no session, or a wrong password is refused, so nothing runs again.
const onError = (error: unknown) => {
  if (!signedOut(error) || queryClient.getQueryData(getGetSessionQueryKey()) === undefined) return
  queryClient.removeQueries({ queryKey: getGetSessionQueryKey() })
  void router.invalidate()
}

const queryClient = new QueryClient({
  queryCache: new QueryCache({ onError }),
  mutationCache: new MutationCache({ onError }),
  // Asking again changes no answer about the request itself, such as no session or nothing there, but a timeout's or a
  // rate limit's
  defaultOptions: { queries: { retry: (failures, error) => !finalAnswer(error) && failures < 3 } },
})

const router = createRouter({
  routeTree,
  context: { queryClient },
  defaultPreload: 'intent',
  // Query owns data freshness, so the router must never serve cached preloads
  defaultPreloadStaleTime: 0,
  scrollRestoration: true,
  // A page that takes a moment to load says so, rather than leave the last one, or nothing, showing
  defaultPendingComponent: PendingPage,
  defaultPendingMs: 500,
})

// A link that its own page replaces leaves focus nowhere; the new page's heading takes it, as after signing in
router.subscribe('onResolved', ({ fromLocation, pathChanged }) => {
  if (fromLocation && pathChanged && (document.activeElement === null || document.activeElement === document.body)) {
    document.getElementById(MAIN_CONTENT_ID)?.focus()
  }
})

// Registers the router type so Link, navigate and hooks are type-checked app-wide
declare module '@tanstack/react-router' {
  interface Register {
    router: typeof router
  }
  // Shown as the page's h1 in the panel header
  interface StaticDataRouteOption {
    title?: string
    // The page fills the panel below the header, edge to edge, and scrolls its own parts
    fill?: boolean
    // The route and its pages take the whole window in place of the app's sidebar, as a project does, and draw their
    // own navigation in it
    workspace?: boolean
  }
}

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  </StrictMode>,
)
