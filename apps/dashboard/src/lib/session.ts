import type { QueryClient } from '@tanstack/react-query'
import { redirect } from '@tanstack/react-router'
import { getGetFirstAdminQueryOptions, getGetSessionQueryOptions, type Permission, type Session } from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'

// The pages anyone can open, signed in or not; going back to one after signing in makes no sense
const signedOutPaths = ['/sign-in', '/setup', '/join', '/reset']

// How long a page change trusts the session it read last: past this, it reads it again, so a role another admin
// changed shows within this long, rather than once the cache happens to empty
const sessionFreshFor = 30_000

// Who the browser's session cookie signs in, with what their role lets them do, or undefined when no one is signed in
// or the session ended
export async function signedInSession(queryClient: QueryClient): Promise<Session | undefined> {
  try {
    return successData(await queryClient.query({ ...getGetSessionQueryOptions(), staleTime: sessionFreshFor }))
  } catch (err) {
    if (err instanceof ApiError && err.status === 401) return undefined
    throw err
  }
}

// Whether Velrod has no account yet, so its first admin is still to be created. Asked afresh each time, as it changes
// once someone creates it.
export async function firstAdminNeeded(queryClient: QueryClient): Promise<boolean> {
  return successData(await queryClient.fetchQuery(getGetFirstAdminQueryOptions())).needed
}

// Changing clusters and nodes, for anyone who sees the page without the means to
export const operateTakes = 'Changing clusters, nodes and projects takes the operator or admin role. An admin can give it to you.'

// For a page that changes things: anyone whose role doesn't give permission goes back to the list it starts from
export function requirePermission(permissions: Permission[], permission: Permission, back: '/clusters' | '/nodes' | '/projects') {
  if (!permissions.includes(permission)) throw redirect({ to: back })
}

/**
 * The page to go back to after signing in, from a sign-in link's redirect parameter, or undefined. Only a page on
 * Velrod itself counts, so a link can't send someone elsewhere once they sign in.
 */
export function safeRedirect(value: unknown): string | undefined {
  if (typeof value !== 'string') return undefined
  let url: URL
  try {
    url = new URL(value, window.location.origin)
  } catch {
    return undefined
  }
  if (url.origin !== window.location.origin || signedOutPaths.includes(url.pathname)) return undefined
  return url.pathname + url.search + url.hash
}
