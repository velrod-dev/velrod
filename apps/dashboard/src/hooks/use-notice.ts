import { useState } from 'react'

/**
 * A page's status line, as for what was just done, for Notice to say. What's said while Velrod is at work, such as that it's
 * deploying, goes once it isn't: how that went shows where it's about.
 */
export function useNotice(busy: boolean) {
  const [notice, setNotice] = useState('')
  const [wasBusy, setWasBusy] = useState(busy)
  if (busy !== wasBusy) {
    setWasBusy(busy)
    if (!busy) setNotice('')
  }
  return [notice, setNotice] as const
}
