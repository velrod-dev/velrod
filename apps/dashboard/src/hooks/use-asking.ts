import { useEffect, useRef, useState } from 'react'
import type { ConfirmDialogHandle } from '@/components/confirm-dialog'

/**
 * A dialog that asks about one of several things, such as a service whose menu has it: ask opens it for one, which asked is
 * from then on, as while it closes.
 */
export function useAsking<T>() {
  const ref = useRef<ConfirmDialogHandle>(null)
  // Boxed, so asking about the same again opens it again
  const [asking, setAsking] = useState<{ about: T }>()
  useEffect(() => {
    if (!asking) return
    // Once this render is done, as a dialog may draw its fields as it opens, to start on the first
    const timer = window.setTimeout(() => ref.current?.open())
    return () => window.clearTimeout(timer)
  }, [asking])
  return { ref, asked: asking?.about, ask: (about: T) => setAsking({ about }) }
}
