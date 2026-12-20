import type { ReactNode } from 'react'

// A tab is a link to one of a page's sections; the router marks the current one with aria-current="page", which
// underlines it
export const tabClass =
  'relative flex h-10 items-center px-3 text-sm text-muted-foreground outline-none focus-visible:outline-hidden hover:text-foreground focus-visible:ring-3 focus-visible:ring-ring focus-visible:ring-inset aria-[current=page]:text-foreground aria-[current=page]:after:absolute aria-[current=page]:after:inset-x-3 aria-[current=page]:after:bottom-0 aria-[current=page]:after:border-b-2 aria-[current=page]:after:border-foreground'

// A page's sections, as links in list items, kept in view as the page scrolls
export function PageTabs({ label, children }: { label: string; children: ReactNode }) {
  return (
    <nav aria-label={label} className="sticky top-0 z-10 shrink-0 border-b bg-background px-1">
      <ul className="flex">{children}</ul>
    </nav>
  )
}
