import { useQueryClient } from '@tanstack/react-query'
import { useRouter } from '@tanstack/react-router'
import { MAIN_CONTENT_ID } from '@/lib/landmarks'

/**
 * For when the browser's session changes, as someone signs in or out, or as someone else: nothing cached may carry
 * over, so the cache empties, the page goes to href, and focus starts from its heading, as the page it was on is gone.
 */
export function useSessionChanged() {
  const queryClient = useQueryClient()
  const router = useRouter()
  return async (href: string, { replace = false } = {}) => {
    queryClient.clear()
    await router.navigate({ href, replace })
    document.getElementById(MAIN_CONTENT_ID)?.focus()
  }
}
