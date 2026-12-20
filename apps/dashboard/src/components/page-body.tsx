import type { ReactNode } from 'react'

// The padded, centred column a page sits in, unless it fills the panel; past 64rem it takes half the room beyond
export function PageBody({ children }: { children: ReactNode }) {
  return (
    <div data-slot="page-body" className="flex-1 px-4 py-3">
      <div className="mx-auto w-full max-w-[calc(64rem_+_(100%_-_64rem)_/_2)]">{children}</div>
    </div>
  )
}
