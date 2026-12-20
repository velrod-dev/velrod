import { useEffect, useRef } from 'react'

// One item of a list, as useFollowed reads it: whether Velrod is taking it out, as deleting a cluster or removing a node
export type Leaving = { id: string; name: string; leaving: boolean }

// What to say once an item that was leaving has gone, or stayed because rolling it back failed
export type LeavingSays = { gone: (name: string) => string; stayed: (name: string) => string }

const leavingIn = <T>(items: T[], leaving: (item: T) => Leaving) =>
  new Map(items.map(leaving).flatMap((l) => (l.leaving ? [[l.id, l.name] as const] : [])))

// Follows the items of a list that are leaving, and says when each has gone or stayed. The function it returns
// follows one from now, as one with little to undo can be gone before the list sees it leaving.
export function useFollowed<T>(items: T[], leaving: (item: T) => Leaving, says: LeavingSays, say: (text: string) => void) {
  const followed = useRef(leavingIn(items, leaving))
  useEffect(() => {
    const now = new Map(items.map(leaving).map((l) => [l.id, l]))
    for (const [id, name] of followed.current) {
      const item = now.get(id)
      if (!item) say(says.gone(name))
      else if (!item.leaving) say(says.stayed(name))
    }
    followed.current = leavingIn(items, leaving)
  }, [items, leaving, says, say])
  return (item: { id: string; name: string }) => void followed.current.set(item.id, item.name)
}
