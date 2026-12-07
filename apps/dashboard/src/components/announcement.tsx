import { useEffect, useRef } from 'react'

// Says what happened at each turn of a run, without reading out every line of the log
export function Announcement({ message }: { message: string }) {
  const ref = useRef<HTMLParagraphElement>(null)
  // A live region that appears with text already in it isn't announced reliably, so it fills in after mounting
  useEffect(() => {
    if (ref.current) ref.current.textContent = message
  }, [message])
  return <p ref={ref} role="status" className="sr-only" />
}
