import type { ReactNode } from 'react'

export const MAIN_CONTENT_ID = 'main-content'

// The page's single h1 doubles as the skip link target, so it must be programmatically focusable
export function PageTitle({ children }: { children: ReactNode }) {
  return (
    <h1 id={MAIN_CONTENT_ID} tabIndex={-1} className="text-2xl font-semibold tracking-tight">
      {children}
    </h1>
  )
}
