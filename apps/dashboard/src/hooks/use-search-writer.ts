import { useRouter, type RegisteredRouter } from '@tanstack/react-router'
import { useCallback, useEffect, useRef } from 'react'

// Every route's search params, which the update for the open page is one of
type Search = RegisteredRouter['latestLocation']['search']

// Soon after the last change, but rarely enough to stay under Safari's limit on history writes
const delay = 300

/**
 * Keeps what the person enters in the page's search params, so reloading or going back brings it back. The updates
 * apply together a moment after the last one, replacing the history entry, and are dropped if the page was left.
 */
export function useSearchWriter() {
  const router = useRouter()
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined)
  const pending = useRef<((search: Search) => Search)[]>([])
  useEffect(() => () => clearTimeout(timer.current), [])

  return useCallback(
    (update: (search: Search) => Search) => {
      pending.current.push(update)
      clearTimeout(timer.current)
      const { pathname } = router.latestLocation
      timer.current = setTimeout(() => {
        const updates = pending.current
        pending.current = []
        const location = router.latestLocation
        if (location.pathname !== pathname) return
        const search = updates.reduce<Search>((next, apply) => apply(next), location.search)
        if (JSON.stringify(search) === JSON.stringify(location.search)) return
        void router.navigate({ to: '.', search, replace: true, resetScroll: false })
      }, delay)
    },
    [router],
  )
}
