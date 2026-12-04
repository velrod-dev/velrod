import { CircleXIcon, SquareTerminalIcon, TriangleAlertIcon } from 'lucide-react'
import { useId, useRef } from 'react'
import type { PrecheckFix, PrecheckResult } from '@/api/api.gen'
import { CopyButton } from '@/components/copy-button'
import { Button } from '@/components/ui/button'
import { plural } from '@/lib/clusters'
import type { NodeIssues } from '@/lib/prechecks'

/**
 * A button that opens every warning and failure of a run, by node, with the commands Velrod has for the ones it can
 * fix. It's a native modal dialog, so the browser keeps focus in it, closes it on Esc and returns focus to the button.
 */
export function ResolveIssues({ nodes }: { nodes: NodeIssues[] }) {
  const dialogRef = useRef<HTMLDialogElement>(null)
  const closeRef = useRef<HTMLButtonElement>(null)
  const titleId = useId()
  const issues = nodes.flatMap((n) => n.issues)
  const fixable = issues.filter((r) => r.fix).length

  let intro = `${plural(issues.length, 'issue', 'issues')} on ${plural(nodes.length, 'node', 'nodes')}.`
  if (fixable === 0) intro += ' None of them can be fixed from the server: each says what to do.'
  else if (fixable === issues.length) intro += ' Each has commands that fix it: run them as root on the node, then check again.'
  else intro += ` ${fixable} of them have commands that fix them: run those as root on the node, then check again. For the rest, each says what to do.`

  return (
    <>
      <Button
        type="button"
        size="sm"
        onClick={() => {
          dialogRef.current?.showModal()
          // React's autoFocus doesn't write the attribute showModal() looks for, so focus goes where it should here
          closeRef.current?.focus()
        }}
      >
        Resolve issues
      </Button>
      <dialog
        ref={dialogRef}
        aria-labelledby={titleId}
        // Clicking outside closes it too, where browsers support closedby; Esc does everywhere
        {...({ closedby: 'any' } as object)}
        className="m-auto max-h-[min(48rem,calc(100dvh-2rem))] w-[min(44rem,calc(100%-2rem))] flex-col rounded-xl bg-popover text-sm text-popover-foreground ring-1 ring-foreground/10 backdrop:bg-black/50 open:flex"
      >
        <header className="flex shrink-0 flex-col gap-1 border-b px-5 py-4">
          <h1 id={titleId} className="text-base font-medium">
            Resolve issues
          </h1>
          <p className="text-muted-foreground">{intro}</p>
        </header>
        {/* Positioned, so the screen reader text in it is placed in it, rather than stretching the dialog */}
        <div className="relative flex min-h-0 flex-1 flex-col gap-5 overflow-y-auto px-5 py-4">
          {nodes.map((node) => (
            <section key={node.nodeId} aria-labelledby={`${titleId}-${node.nodeId}`} className="flex flex-col gap-1">
              <h2 id={`${titleId}-${node.nodeId}`} className="font-medium">
                {node.name}
              </h2>
              <ul className="flex flex-col divide-y">
                {node.issues.map((result) => (
                  <Issue key={result.check} result={result} />
                ))}
              </ul>
            </section>
          ))}
        </div>
        <form method="dialog" className="flex shrink-0 justify-end border-t px-5 py-3">
          {/* Nothing here changes a server, so focus starts on the way out */}
          <Button ref={closeRef} type="submit" variant="outline">
            Close
          </Button>
        </form>
      </dialog>
    </>
  )
}

function Issue({ result }: { result: PrecheckResult }) {
  const failed = result.status === 'failed'
  const Icon = failed ? CircleXIcon : TriangleAlertIcon
  return (
    <li className="flex flex-col gap-3 py-3">
      <div className="flex items-start gap-2">
        <Icon aria-hidden="true" className={failed ? 'mt-0.5 size-4 shrink-0 text-destructive' : 'mt-0.5 size-4 shrink-0 text-warning'} />
        <div className="flex min-w-0 flex-col gap-0.5">
          <h3 className="font-medium">
            <span className="sr-only">{failed ? 'Failed: ' : 'Warning: '}</span>
            {result.title}
          </h3>
          <p className="text-muted-foreground">{result.message}</p>
        </div>
      </div>
      {result.fix ? <FixCommands fix={result.fix} /> : null}
    </li>
  )
}

// The fix as a block of its own: what it does above, and its commands in a terminal panel, each after a root prompt
// that copying leaves out. The panel is dark in both themes, so it never reads as part of the message.
function FixCommands({ fix }: { fix: PrecheckFix }) {
  return (
    <figure className="ml-6 overflow-hidden rounded-lg border">
      <figcaption className="flex items-center gap-2 border-b bg-muted py-1 pr-1 pl-3">
        <SquareTerminalIcon aria-hidden="true" className="size-4 shrink-0 text-muted-foreground" />
        <p className="min-w-0 flex-1 py-1">
          <span className="font-medium">Fix</span>
          <span className="text-muted-foreground"> · {fix.summary}</span>
        </p>
        <CopyButton text={fix.commands.join('\n')} label="Copy the commands" />
      </figcaption>
      <pre className="bg-zinc-950 px-3 py-2.5 font-mono text-xs leading-5 whitespace-pre-wrap text-zinc-100 wrap-anywhere">
        <code>
          {fix.commands.map((command, i) => (
            // Wrapped lines hang under the command rather than the prompt
            <span key={i} className="block pl-[2ch] -indent-[2ch]">
              <span aria-hidden="true" className="text-zinc-500 select-none">
                #{' '}
              </span>
              {command}
            </span>
          ))}
        </code>
      </pre>
    </figure>
  )
}
