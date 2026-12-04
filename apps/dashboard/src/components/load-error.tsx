import { useEffect } from 'react'
import { useQueryErrorResetBoundary } from '@tanstack/react-query'
import { useRouter } from '@tanstack/react-router'
import { RotateCwIcon } from 'lucide-react'
import { Button } from '@/components/ui/button'

// A route's errorComponent when its data fails to load: what failed, why, and a retry
export function LoadError({ title, error }: { title: string; error: unknown }) {
  const router = useRouter()
  const queryErrorResetBoundary = useQueryErrorResetBoundary()

  // Let the failed query run again when the route retries
  useEffect(() => {
    queryErrorResetBoundary.reset()
  }, [queryErrorResetBoundary])

  return (
    // Centred, since it's all the page shows
    <div role="alert" className="mx-auto flex w-full max-w-2xl flex-col items-start gap-3 rounded-lg border border-destructive/40 p-4">
      <p className="font-medium">{title}</p>
      <p className="text-sm text-muted-foreground">Check that the Velrod API is running, then try again.</p>
      <p className="text-sm text-muted-foreground">
        Details: {error instanceof Error ? error.message : String(error)}
      </p>
      <Button variant="outline" onClick={() => router.invalidate()}>
        <RotateCwIcon aria-hidden="true" />
        Try again
      </Button>
    </div>
  )
}
