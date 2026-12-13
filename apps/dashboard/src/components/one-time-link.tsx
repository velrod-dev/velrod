import type { Ref } from 'react'
import { CopyButton } from '@/components/copy-button'

/**
 * A link Velrod shows once, as it keeps only its token's hash: all of it, wrapped, so it can be checked, with a button
 * that copies it. A click selects it whole, for copying by hand. again says what to do if it's lost.
 */
export function OneTimeLink({ label, link, again, copyRef }: { label: string; link: string; again: string; copyRef?: Ref<HTMLButtonElement> }) {
  return (
    <figure className="flex flex-col gap-2">
      <figcaption className="text-sm font-medium">{label}</figcaption>
      <div className="flex items-start gap-2">
        <code className="min-w-0 flex-1 rounded-lg border bg-muted/50 px-3 py-2 font-mono text-xs leading-5 break-all select-all">
          {link}
        </code>
        <CopyButton ref={copyRef} text={link}>
          Copy link
        </CopyButton>
      </div>
      <p className="text-sm text-muted-foreground">Velrod keeps no copy, so it can't show this link again. {again}</p>
    </figure>
  )
}
