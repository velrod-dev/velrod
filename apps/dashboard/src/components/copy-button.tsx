import { useEffect, useRef, useState, type ReactNode, type Ref } from 'react'
import { CheckIcon, CopyIcon, XIcon } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'

type Outcome = 'copied' | 'failed'

// VoiceOver skips a message identical to the previous one, so a repeat gets an unspoken no-break space
let lastMessage = ''

// Says what gets copied: in its visible text, or with label for an icon-only button. text can be built on click.
export function CopyButton({
  ref,
  text,
  children,
  label,
  disabled,
  className,
}: {
  // For moving focus to it, as a dialog that opens on it does
  ref?: Ref<HTMLButtonElement>
  text: string | (() => string)
  children?: ReactNode
  label?: string
  disabled?: boolean
  className?: string
}) {
  const [outcome, setOutcome] = useState<Outcome>()
  const [message, setMessage] = useState('')
  const timer = useRef<number>(undefined)
  const frame = useRef<number>(undefined)

  useEffect(
    () => () => {
      clearTimeout(timer.current)
      cancelAnimationFrame(frame.current ?? 0)
    },
    [],
  )

  const report = (ok: boolean) => {
    clearTimeout(timer.current)
    cancelAnimationFrame(frame.current ?? 0)
    let next = ok ? 'Copied' : 'Copy failed'
    if (next === lastMessage) next += ' '
    lastMessage = next
    setOutcome(ok ? 'copied' : 'failed')
    // Empty the live region first and refill it next frame, so a repeat is a change worth announcing
    setMessage('')
    frame.current = requestAnimationFrame(() => setMessage(next))
    timer.current = window.setTimeout(() => {
      setOutcome(undefined)
      setMessage('')
    }, 2000)
  }

  // Never disabled while showing feedback: copying again is harmless, and disabling would drop focus. Velrod is
  // served over HTTPS only, so navigator.clipboard is always there, though the browser can still refuse.
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(typeof text === 'function' ? text() : text)
      report(true)
    } catch {
      report(false)
    }
  }

  const Icon = outcome === 'copied' ? CheckIcon : outcome === 'failed' ? XIcon : CopyIcon

  return (
    <span className={cn('relative inline-flex', className)}>
      <Button
        ref={ref}
        type="button"
        variant="outline"
        size={children ? 'sm' : 'icon'}
        aria-label={children ? undefined : label}
        title={children ? undefined : label}
        disabled={disabled}
        onClick={copy}
        data-copied={outcome === 'copied' ? '' : undefined}
        data-failed={outcome === 'failed' ? '' : undefined}
        className="data-failed:text-destructive"
      >
        <Icon aria-hidden="true" />
        {children}
      </Button>
      {/* The bubble is the live region; inside the button it would not be announced, since a button's content is presentational */}
      <span
        role="status"
        className={cn(
          'pointer-events-none absolute bottom-full left-1/2 mb-1.5 -translate-x-1/2 rounded-md bg-foreground px-2 py-1 text-xs whitespace-nowrap text-background transition-opacity',
          message ? 'opacity-100' : 'opacity-0',
        )}
      >
        {message}
      </span>
    </span>
  )
}
