import type { ReactNode } from 'react'

// The padded, centred column a page sits in, unless it fills the panel itself
export function PageBody({ children }: { children: ReactNode }) {
  return (
    <div className="flex-1 px-4 py-5">
      <div className="mx-auto w-full max-w-5xl">{children}</div>
    </div>
  )
}
