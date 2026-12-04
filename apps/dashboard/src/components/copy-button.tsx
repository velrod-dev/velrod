import { useEffect, useRef, useState, type MouseEvent, type ReactNode } from 'react'
import { CheckIcon, CopyIcon, XIcon } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'

type Outcome = 'copied' | 'failed'

// VoiceOver skips a message identical to the previous one, so a repeat gets an unspoken no-break space
let lastMessage = ''

// Velrod is often served over plain HTTP on a LAN, where navigator.clipboard does not exist.
// The legacy path needs the click's user activation, so it runs synchronously in that handler.
// The field goes in host, since a modal dialog makes everything outside it inert, and an inert field can't be selected.
function legacyCopy(text: string, host: Element) {
  const previousFocus = document.activeElement
  const field = Object.assign(document.createElement('textarea'), { value: text })
  field.setAttribute('readonly', '')
  field.style.cssText = 'position:fixed;inset-block-start:0;opacity:0'
  host.append(field)
  field.select()
  try {
    return document.execCommand('copy')
  } finally {
    field.remove()
    if (previousFocus instanceof HTMLElement) previousFocus.focus({ preventScroll: true })
  }
}

async function writeToClipboard(text: string, host: Element) {
  try {
    await navigator.clipboard.writeText(text)
  } catch {
    if (!legacyCopy(text, host)) throw new Error('Copy failed')
  }
}

// Says what gets copied: in its visible text, or with label for an icon-only button. text can be built on click.
export function CopyButton({
  text,
  children,
  label,
  disabled,
  className,
}: {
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

  // Never disabled while showing feedback: copying again is harmless, and disabling would drop focus
  const copy = async (event: MouseEvent<HTMLButtonElement>) => {
    const host = event.currentTarget.closest('dialog') ?? document.body
    try {
      await writeToClipboard(typeof text === 'function' ? text() : text, host)
      report(true)
    } catch {
      report(false)
    }
  }

  const Icon = outcome === 'copied' ? CheckIcon : outcome === 'failed' ? XIcon : CopyIcon

  return (
    <span className={cn('relative inline-flex', className)}>
      <Button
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
