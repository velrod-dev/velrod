import { useMatches } from '@tanstack/react-router'
import { LoaderCircleIcon } from 'lucide-react'
import { cn } from '@/lib/utils'

// A page whose data is slow to come, said while it loads; padded as the layout pads a page, unless the layout pads it
export function PendingPage() {
  const padded = useMatches({
    select: (matches) => matches.at(-1)?.staticData.fill === true || !matches.some((m) => m.routeId === '/_signed-in' && m.status === 'success'),
  })
  return (
    <>
      {/* The router titles a page once it loads, so on a first load the tab needs one meanwhile */}
      <title>Velrod</title>
      <p role="status" className={cn('flex items-center gap-2 text-sm text-muted-foreground', padded && 'px-4 py-3')}>
        <LoaderCircleIcon aria-hidden="true" className="size-4 motion-safe:animate-spin" />
        Loading…
      </p>
    </>
  )
}
