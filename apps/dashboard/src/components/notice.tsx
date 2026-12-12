import { useEffect, useRef } from 'react'

// A page's status line, as for what was just done. A live region that appears with text already in it isn't announced
// reliably, so it fills in after mounting.
export function Notice({ message }: { message: string }) {
  const ref = useRef<HTMLParagraphElement>(null)
  useEffect(() => {
    if (ref.current) ref.current.textContent = message
  }, [message])
  // Visually hidden while empty so it takes no space
  return <p ref={ref} role="status" className="text-sm empty:sr-only" />
}
