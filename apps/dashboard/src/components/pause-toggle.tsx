import { useQueryClient } from '@tanstack/react-query'
import { PauseIcon, PlayIcon } from 'lucide-react'
import { Button } from '@/components/ui/button'

// Holds a page that updates itself still, to read it as it is; resuming fetches what's new at once rather than at the
// next read. On narrow screens it shows only its first word, to leave the header room for the page's name.
export function PauseToggle({ paused, onChange, className }: { paused: boolean; onChange: (paused: boolean) => void; className?: string }) {
  const queryClient = useQueryClient()
  const Icon = paused ? PlayIcon : PauseIcon
  return (
    <Button
      variant="ghost"
      size="sm"
      className={className}
      onClick={() => {
        onChange(!paused)
        if (paused) void queryClient.refetchQueries({ type: 'active' })
      }}
    >
      <Icon data-icon="inline-start" aria-hidden="true" />
      <span>
        {paused ? 'Resume' : 'Pause'}
        <span className="max-sm:sr-only"> updates</span>
      </span>
    </Button>
  )
}
