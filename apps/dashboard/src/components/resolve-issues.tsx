import { useQueryClient } from '@tanstack/react-query'
import { CircleXIcon, RotateCcwIcon, TriangleAlertIcon } from 'lucide-react'
import { useEffect, useId, useRef, useState, type ReactNode } from 'react'
import { useFixPrecheckIssues, type PrecheckFix, type PrecheckResult, type PrecheckRun } from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'
import { CopyButton } from '@/components/copy-button'
import { FormErrors } from '@/components/form-field'
import { Button } from '@/components/ui/button'
import { plural } from '@/lib/clusters'
import { latestPrecheckQuery, type NodeIssues } from '@/lib/prechecks'

type Step = 'pick' | 'confirm'

const fixKey = (nodeId: string, check: string) => `${nodeId}:${check}`

/**
 * A button that opens every warning and failure of a run, by node. For the ones Velrod can fix, it shows the commands,
 * and runs the ones picked, as root, once a second step that lists them all is confirmed; then it checks again. It's a
 * native modal dialog, so the browser keeps focus in it, closes it on Esc and returns focus to the button.
 */
export function ResolveIssues({
  clusterId,
  run,
  nodes,
  onStarted,
}: {
  clusterId: string
  run: PrecheckRun
  nodes: NodeIssues[]
  onStarted: () => void
}) {
  const queryClient = useQueryClient()
  const dialogRef = useRef<HTMLDialogElement>(null)
  const closeRef = useRef<HTMLButtonElement>(null)
  const reviewRef = useRef<HTMLButtonElement>(null)
  const backRef = useRef<HTMLButtonElement>(null)
  const bodyRef = useRef<HTMLDivElement>(null)
  const titleId = useId()
  const [step, setStep] = useState<Step>('pick')
  const [picked, setPicked] = useState<Set<string>>(new Set())
  const [error, setError] = useState<string>()
  const fix = useFixPrecheckIssues()

  const issues = nodes.flatMap((n) => n.issues)
  const fixable = nodes.flatMap((n) => n.issues.filter((r) => r.fix).map((r) => fixKey(n.nodeId, r.check)))
  // What runs, node by node, in the order the dialog lists it, which is the order the server applies them in
  const chosen = nodes
    .map((n) => ({ ...n, issues: n.issues.filter((r) => r.fix && picked.has(fixKey(n.nodeId, r.check))) }))
    .filter((n) => n.issues.length > 0)
  const count = chosen.reduce((sum, n) => sum + n.issues.length, 0)

  // Each step's buttons replace the other's, so focus moves with them: on the confirmation, to Back, the safe choice.
  // Each step starts at its top, rather than where the last was scrolled to.
  useEffect(() => {
    bodyRef.current?.scrollTo({ top: 0 })
    if (step === 'confirm') backRef.current?.focus()
    else if (dialogRef.current?.open) reviewRef.current?.focus()
  }, [step])

  const open = () => {
    setStep('pick')
    setPicked(new Set(fixable))
    setError(undefined)
    dialogRef.current?.showModal()
    // React's autoFocus doesn't write the attribute showModal() looks for, so focus goes where it should here
    closeRef.current?.focus()
  }

  const toggle = (key: string, on: boolean) =>
    setPicked((prev) => {
      const next = new Set(prev)
      if (on) next.add(key)
      else next.delete(key)
      return next
    })

  const runFixes = () => {
    setError(undefined)
    const fixes = chosen.flatMap((n) => n.issues.map((r) => ({ nodeId: n.nodeId, check: r.check })))
    fix.mutate(
      { runId: run.id, data: { fixes } },
      {
        onSuccess: (res) => {
          onStarted()
          queryClient.setQueryData(latestPrecheckQuery(clusterId).queryKey, successData(res))
          dialogRef.current?.close()
        },
        onError: (err) => {
          // Another run started or finished since these results: the page catches up, and the dialog says why
          if (err instanceof ApiError && err.status === 409) {
            void queryClient.invalidateQueries({ queryKey: latestPrecheckQuery(clusterId).queryKey })
          }
          setError(err.problem?.detail ?? err.message)
        },
      },
    )
  }

  let intro = `${plural(issues.length, 'issue', 'issues')} on ${plural(nodes.length, 'node', 'nodes')}.`
  if (fixable.length === 0) intro += ' None of them can be fixed from the server: each says what to do.'
  else if (fixable.length === issues.length)
    intro += ' Velrod can fix each of them: pick the fixes to run, and it runs them as root on their nodes, then checks again.'
  else
    intro += ` Velrod can fix ${fixable.length} of them: pick the fixes to run, and it runs them as root on their nodes, then checks again. For the rest, each says what to do.`

  return (
    <>
      <Button type="button" size="sm" onClick={open}>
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
            {step === 'pick' ? 'Resolve issues' : `Run ${plural(count, 'fix', 'fixes')} as root?`}
          </h1>
          <p className="text-muted-foreground">
            {step === 'pick'
              ? intro
              : 'Velrod logs in to each node over SSH and runs these commands as root, in this order. Then it checks every node again, and the log shows each command and what it printed.'}
          </p>
        </header>
        {/* Positioned, so the screen reader text in it is placed in it, rather than stretching the dialog */}
        <div ref={bodyRef} className="relative flex min-h-0 flex-1 flex-col gap-5 overflow-y-auto px-5 py-4">
          {step === 'pick'
            ? nodes.map((node) => (
                <section key={node.nodeId} aria-labelledby={`${titleId}-${node.nodeId}`} className="flex flex-col gap-1">
                  <h2 id={`${titleId}-${node.nodeId}`} className="font-medium">
                    {node.name}
                  </h2>
                  <ul className="flex flex-col divide-y">
                    {node.issues.map((result) => {
                      const key = fixKey(node.nodeId, result.check)
                      return (
                        <Issue
                          key={result.check}
                          result={result}
                          node={node.name}
                          picked={picked.has(key)}
                          onPick={(on) => toggle(key, on)}
                        />
                      )
                    })}
                  </ul>
                </section>
              ))
            : chosen.map((node) => (
                <ConfirmNode key={node.nodeId} id={`${titleId}-confirm-${node.nodeId}`} name={node.name} fixes={node.issues} />
              ))}
        </div>
        <footer className="flex shrink-0 flex-col gap-3 border-t px-5 py-3">
          <FormErrors title="The fixes didn't start." errors={error ? [error] : []} />
          {step === 'pick' ? (
            <form method="dialog" className="flex flex-wrap justify-end gap-2">
              {/* Nothing in this step changes a server, so focus starts on the way out */}
              <Button ref={closeRef} type="submit" variant="outline">
                Close
              </Button>
              {fixable.length > 0 ? (
                <Button ref={reviewRef} type="button" disabled={count === 0} onClick={() => setStep('confirm')}>
                  Run {plural(count, 'fix', 'fixes')}…
                </Button>
              ) : null}
            </form>
          ) : (
            <div className="flex flex-wrap justify-end gap-2">
              <Button
                ref={backRef}
                type="button"
                variant="outline"
                disabled={fix.isPending}
                onClick={() => {
                  setStep('pick')
                  setError(undefined)
                }}
              >
                Back
              </Button>
              <Button type="button" onClick={runFixes} disabled={fix.isPending}>
                {fix.isPending ? 'Starting…' : 'Run as root'}
              </Button>
            </div>
          )}
        </footer>
      </dialog>
    </>
  )
}

function Issue({
  result,
  node,
  picked,
  onPick,
}: {
  result: PrecheckResult
  node: string
  picked: boolean
  onPick: (on: boolean) => void
}) {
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
      {result.fix ? (
        <FixCommands
          fix={result.fix}
          copy
          caption={
            <label className="flex min-w-0 flex-1 cursor-pointer items-start gap-2 py-1">
              <input
                type="checkbox"
                checked={picked}
                onChange={(e) => onPick(e.target.checked)}
                className="mt-0.5 size-4 shrink-0 cursor-pointer accent-primary"
              />
              <span>
                {/* Spoken in place of "Fix", which alone wouldn't say which issue or node */}
                <span className="sr-only">
                  Run the fix for {result.title} on {node}:{' '}
                </span>
                <span aria-hidden="true">
                  <span className="font-medium">Fix</span> ·{' '}
                </span>
                <span className="text-muted-foreground">{result.fix.summary}</span>
              </span>
            </label>
          }
        />
      ) : null}
    </li>
  )
}

// A node's picked fixes as the confirmation lists them, and the restart after them if one asks for it
function ConfirmNode({ id, name, fixes }: { id: string; name: string; fixes: PrecheckResult[] }) {
  return (
    <section aria-labelledby={id} className="flex flex-col gap-3">
      <h2 id={id} className="font-medium">
        {name}
      </h2>
      {fixes.map((r) =>
        r.fix ? (
          <FixCommands
            key={r.check}
            fix={r.fix}
            caption={
              <p className="min-w-0 flex-1 py-1.5">
                <span className="font-medium">{r.title}</span>
                <span className="text-muted-foreground"> · {r.fix.summary}</span>
              </p>
            }
          />
        ) : null,
      )}
      {fixes.some((r) => r.fix?.restart) ? (
        <p className="flex items-start gap-2">
          <RotateCcwIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-warning" />
          Then Velrod restarts {name}, which takes it offline for a minute or so, and waits for it to come back.
        </p>
      ) : null}
    </section>
  )
}

// The fix as a block of its own: a caption above, and its commands in a terminal panel, each after a root prompt
// that copying leaves out. The panel is dark in both themes, so it never reads as part of the message.
function FixCommands({ fix, caption, copy = false }: { fix: PrecheckFix; caption: ReactNode; copy?: boolean }) {
  return (
    <figure className="overflow-hidden rounded-lg border sm:ml-6">
      <figcaption className="flex items-center gap-2 border-b bg-muted py-1 pr-1 pl-3">
        {caption}
        {copy ? <CopyButton text={fix.commands.join('\n')} label="Copy the commands" /> : null}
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
