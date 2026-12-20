import type { ReactNode } from 'react'

// A page's sections, as links in list items, kept in view as the page scrolls
export function PageTabs({ label, children }: { label: string; children: ReactNode }) {
  return (
    <nav aria-label={label} className="sticky top-0 z-10 shrink-0 border-b bg-background px-1">
      <ul className="flex">{children}</ul>
    </nav>
  )
}
