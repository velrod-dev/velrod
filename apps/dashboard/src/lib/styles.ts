import { cn } from '@/lib/utils'

// Focus as the dashboard draws it: a solid ring, and an outline in a forced-colors theme, which drops the ring
export const focusRing = 'outline-none focus-visible:outline-hidden focus-visible:ring-3 focus-visible:ring-ring'

// A NativeSelect among a form's text inputs, as tall as they are
export const fieldSelect = 'w-full [&>select]:h-9 pointer-coarse:[&>select]:h-12'

// A link among other text, underlined; or, where its place says it's a link, as heading a row, underlined on hover
export const textLink = (inline = false) => cn('rounded-sm underline-offset-4', focusRing, inline ? 'underline' : 'hover:underline')

// A tab is a link to one of a page's sections; the router marks the current one with aria-current="page", which
// underlines it
export const tabClass =
  cn(focusRing, 'relative flex h-10 items-center px-3 text-sm text-muted-foreground hover:text-foreground focus-visible:ring-inset aria-[current=page]:text-foreground aria-[current=page]:after:absolute aria-[current=page]:after:inset-x-3 aria-[current=page]:after:bottom-0 aria-[current=page]:after:border-b-2 aria-[current=page]:after:border-foreground')
