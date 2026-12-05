import { useQuery, useQueryClient } from '@tanstack/react-query'
import { RotateCcwIcon } from 'lucide-react'
import { useId, useState } from 'react'
import { getListAppliedFixesQueryOptions, useStartChecksRollback, type AppliedFix, type Cluster } from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'
import { CommandBlock } from '@/components/command-block'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { plural } from '@/lib/clusters'
import { latestPrecheckQuery } from '@/lib/prechecks'
import { latestRollbackQuery } from '@/lib/rollbacks'
import { latestSetupQuery } from '@/lib/setups'

/**
 * The button that rolls the node checks back, and the dialog that says what that removes first. A checkbox, off to
 * begin with, says whether the fixes the checks ran are undone too, and with it on, the dialog shows what undoing each
 * one runs on its node.
 */
export function RollBackChecks({ cluster, label, onStarted }: { cluster: Cluster; label: string; onStarted: () => void }) {
  const queryClient = useQueryClient()
  const start = useStartChecksRollback()
  const [error, setError] = useState<string>()
  const [opened, setOpened] = useState(false)
  const [undo, setUndo] = useState(false)
  const checkboxId = useId()
  // Fetched when the dialog opens, so it shows the fixes as they are then
  const fixes = useQuery({ ...getListAppliedFixesQueryOptions(cluster.id), enabled: opened, select: successData, staleTime: 0 })
  const list = fixes.data?.fixes ?? []
  const undoable = list.filter((f) => f.undo.length > 0)
  const undoing = undo && undoable.length > 0

  const confirm = (close: () => void) => {
    setError(undefined)
    start.mutate(
      { clusterId: cluster.id, data: { undoFixes: undoing } },
      {
        onSuccess: (res) => {
          onStarted()
          queryClient.setQueryData(latestRollbackQuery(cluster.id).queryKey, successData(res))
          close()
        },
        onError: (err) => {
          if (err instanceof ApiError && err.status === 409) {
            void queryClient.invalidateQueries({ queryKey: latestPrecheckQuery(cluster.id).queryKey })
            void queryClient.invalidateQueries({ queryKey: latestSetupQuery(cluster.id).queryKey })
            void queryClient.invalidateQueries({ queryKey: latestRollbackQuery(cluster.id).queryKey })
          }
          setError(err.problem?.detail ?? err.message)
        },
      },
    )
  }

  let body
  if (fixes.isPending) body = <p className="text-muted-foreground">Finding the fixes Velrod ran…</p>
  else if (fixes.isError) body = <p className="text-destructive">Couldn't find the fixes Velrod ran: {fixes.error.message}</p>
  else if (list.length === 0) body = <p className="text-muted-foreground">Velrod ran no fixes on these nodes, so only the checks go.</p>
  else {
    body = (
      <>
        <div className="flex items-start gap-2">
          <input
            id={checkboxId}
            type="checkbox"
            checked={undo}
            disabled={undoable.length === 0}
            onChange={(e) => setUndo(e.target.checked)}
            className="mt-0.5 size-4 shrink-0 cursor-pointer accent-primary disabled:cursor-not-allowed"
          />
          <label htmlFor={checkboxId} className="cursor-pointer">
            <span className="font-medium">Also undo the fixes Velrod ran</span>
            <span className="block text-muted-foreground">
              {undoable.length === 0
                ? "None of them can be undone, so they stay."
                : `Velrod undoes ${plural(undoable.length, 'fix', 'fixes')}, newest first, as root on each node. Left unticked, the fixes stay, and only the checks go.`}
            </span>
          </label>
        </div>
        {cluster.nodes.map((node) => {
          const mine = list.filter((f) => f.nodeId === node.id)
          return mine.length > 0 ? <NodeFixes key={node.id} name={node.name} fixes={mine} undo={undoing} /> : null
        })}
      </>
    )
  }

  return (
    <ConfirmDialog
      label={label}
      title={`Roll back the node checks on ${cluster.name}?`}
      intro="Velrod removes every check of these nodes, as if none ran, so the cluster shows as never checked, ready to check again."
      confirm={undoing ? `Roll back and undo ${plural(undoable.length, 'fix', 'fixes')}` : 'Roll back'}
      destructive
      pending={start.isPending}
      error={error}
      errorTitle="The rollback didn't start."
      onOpen={() => {
        setError(undefined)
        setUndo(false)
        setOpened(true)
        void fixes.refetch()
      }}
      onConfirm={confirm}
    >
      {body}
    </ConfirmDialog>
  )
}

// A node's fixes, newest first: what undoing each runs once the box is ticked, or why it can't be undone
function NodeFixes({ name, fixes, undo }: { name: string; fixes: AppliedFix[]; undo: boolean }) {
  return (
    <section className="flex flex-col gap-2">
      <h2 className="font-medium">{name}</h2>
      <ul className="flex flex-col gap-2">
        {fixes.map((f) => (
          <li key={`${f.runId}/${f.check}`} className="flex flex-col gap-1.5">
            {f.irreversible ? (
              <p>
                {f.title}: <span className="text-muted-foreground">stays. {f.irreversible}</span>
              </p>
            ) : undo ? (
              <CommandBlock commands={f.undo} caption={<span className="min-w-0 flex-1 py-1">Undoing the fix for {f.title}</span>} />
            ) : (
              <p>
                {f.title}: <span className="text-muted-foreground">{f.summary}</span>
              </p>
            )}
          </li>
        ))}
      </ul>
      {undo && fixes.some((f) => f.undoRestart) ? (
        <p className="flex items-start gap-2">
          <RotateCcwIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-warning" />
          Then Velrod restarts {name}, which takes it offline for a minute or so, and waits for it to come back.
        </p>
      ) : null}
    </section>
  )
}
