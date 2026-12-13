import { useQuery } from '@tanstack/react-query'
import { useLocation } from '@tanstack/react-router'
import { ApiError } from '@/api/fetch'

/**
 * The token after the # of a link Velrod made, and what it opens, from open: null once the link has ended, as the API
 * answers 404. Read from the location rather than in a loader, since pasting another link over this one changes only
 * what's after the #, which reruns no loader. Any other failure goes to the route's error screen.
 */
export function useOpenedLink<T>(kind: string, open: (token: string) => Promise<T>) {
  const token = useLocation({ select: (location) => location.hash })
  const opened = useQuery({
    queryKey: [kind, token],
    // A query can't resolve to undefined, so an ended link is null
    queryFn: async (): Promise<T | null> => {
      try {
        return await open(token)
      } catch (err) {
        if (err instanceof ApiError && err.status === 404) return null
        throw err
      }
    },
    enabled: !!token,
    retry: false,
    throwOnError: true,
  })
  return { token, opened }
}
