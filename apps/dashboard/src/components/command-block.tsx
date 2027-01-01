import type { ReactNode } from 'react'
import { CopyButton } from '@/components/copy-button'
import { cn } from '@/lib/utils'

// Code as a block of its own: a caption above, with what goes beside it, and the code in a terminal panel, which is dark in
// both themes, so it never reads as part of the text around it.
export function CodeBlock({ caption, className, children }: { caption: ReactNode; className?: string; children: ReactNode }) {
  return (
    <figure className={cn('overflow-hidden rounded-lg border', className)}>
      <figcaption className="flex items-center gap-2 border-b bg-muted py-1 pe-1 ps-3">{caption}</figcaption>
      <pre className="bg-terminal px-3 py-2.5 font-mono text-xs leading-5 whitespace-pre-wrap text-terminal-foreground wrap-anywhere">
        <code>{children}</code>
      </pre>
    </figure>
  )
}

// Commands as such a block, each after a root prompt that copying leaves out.
export function CommandBlock({
  commands,
  caption,
  copy = false,
  className,
}: {
  commands: string[]
  caption: ReactNode
  copy?: boolean
  className?: string
}) {
  return (
    <CodeBlock
      className={className}
      caption={
        <>
          {caption}
          {copy ? <CopyButton text={commands.join('\n')} label="Copy the commands" /> : null}
        </>
      }
    >
      {commands.map((command, i) => (
        // Wrapped lines hang under the command rather than the prompt
        <span key={i} className="block ps-[2ch] -indent-[2ch]">
          <span aria-hidden="true" className="text-terminal-muted select-none">
            #{' '}
          </span>
          {command}
        </span>
      ))}
    </CodeBlock>
  )
}
