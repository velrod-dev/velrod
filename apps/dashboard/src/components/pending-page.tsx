import { LoaderCircleIcon } from 'lucide-react'

// A page whose data is slow to come, said while it loads; padded as a page is, unless in the column that pads one
export function PendingPage() {
  return (
    <>
      {/* The router titles a page once it loads, so on a first load the tab needs one meanwhile */}
      <title>Velrod</title>
      <p role="status" className="flex items-center gap-2 px-4 py-3 text-sm text-muted-foreground in-data-[slot=page-body]:p-0">
        <LoaderCircleIcon aria-hidden="true" className="size-4 motion-safe:animate-spin" />
        Loading…
      </p>
    </>
  )
}
