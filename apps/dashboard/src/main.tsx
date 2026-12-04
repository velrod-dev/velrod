import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { RouterProvider, createRouter } from '@tanstack/react-router'
import { routeTree } from './routeTree.gen'
import './index.css'

const queryClient = new QueryClient()

const router = createRouter({
  routeTree,
  context: { queryClient },
  defaultPreload: 'intent',
  // Query owns data freshness, so the router must never serve cached preloads
  defaultPreloadStaleTime: 0,
  scrollRestoration: true,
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
  }
}

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  </StrictMode>,
)
