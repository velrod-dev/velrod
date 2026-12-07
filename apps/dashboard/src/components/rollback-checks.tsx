import { useQuery, useQueryClient } from '@tanstack/react-query'
import { RotateCcwIcon } from 'lucide-react'
import { useId, useState } from 'react'
import {
  getGetNodeQueryKey,
  getListAppliedFixesQueryOptions,
  getListNodeAppliedFixesQueryOptions,
  useStartChecksRollback,
  useStartNodeChecksRollback,
  type AppliedFix,
  type Cluster,
  type Node,
  type Rollback,
} from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'
import { CommandBlock } from '@/components/command-block'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { plural } from '@/lib/clusters'
import { latestNodePrecheckQuery, latestPrecheckQuery } from '@/lib/prechecks'
import { latestNodeRollbackQuery, latestRollbackQuery } from '@/lib/rollbacks'
import { latestSetupQuery } from '@/lib/setups'

/**
 * The button that rolls the node checks back, and the dialog that says what that removes first: the whole cluster's, or
 * with node, that node's own, as it joins a cluster that's set up. A checkbox, off to begin with, says whether the fixes
 * the checks ran are undone too, and with it on, the dialog shows what undoing each one runs on its node.
 */
export function RollBackChecks({
  cluster,
  node,
  label,
  onStarted,
}: {
  cluster: Cluster
  node?: Node
  label: string
  onStarted: () => void
}) {
  const queryClient = useQueryClient()
  const startCluster = useStartChecksRollback()
  const startNode = useStartNodeChecksRollback()
  const [error, setError] = useState<string>()
  const [opened, setOpened] = useState(false)
  const [undo, setUndo] = useState(false)
  const checkboxId = useId()
  // Fetched when the dialog opens, so it shows the fixes as they are then; only the one in scope is ever asked
  const clusterFixes = useQuery({ ...getListAppliedFixesQueryOptions(cluster.id), enabled: opened && !node, select: successData, staleTime: 0 })
  const nodeFixes = useQuery({ ...getListNodeAppliedFixesQueryOptions(node?.id ?? ''), enabled: opened && !!node, select: successData, staleTime: 0 })
  const fixes = node ? nodeFixes : clusterFixes
  const list = fixes.data?.fixes ?? []
  const undoable = list.filter((f) => f.undo.length > 0)
  const undoing = undo && undoable.length > 0
  const where = node ? node.name : 'these nodes'

  const confirm = (close: () => void) => {
    setError(undefined)
    const started = (rollback: Rollback) => {
      onStarted()
      queryClient.setQueryData((node ? latestNodeRollbackQuery(node.id) : latestRollbackQuery(cluster.id)).queryKey, rollback)
      close()
    }
    const failed = (err: ApiError) => {
      if (err.status === 409) {
        // Something started or finished since the page last looked, which it catches up with
        const stale = node
          ? [latestNodePrecheckQuery(node.id).queryKey, latestNodeRollbackQuery(node.id).queryKey, getGetNodeQueryKey(node.id)]
          : [latestPrecheckQuery(cluster.id).queryKey, latestSetupQuery(cluster.id).queryKey, latestRollbackQuery(cluster.id).queryKey]
        for (const queryKey of stale) void queryClient.invalidateQueries({ queryKey })
      }
      setError(err.problem?.detail ?? err.message)
    }
    if (node) {
      startNode.mutate({ nodeId: node.id, data: { undoFixes: undoing } }, { onSuccess: (res) => started(successData(res)), onError: failed })
    } else {
      startCluster.mutate({ clusterId: cluster.id, data: { undoFixes: undoing } }, { onSuccess: (res) => started(successData(res)), onError: failed })
    }
  }

  let body
  if (fixes.isPending) body = <p className="text-muted-foreground">Finding the fixes Velrod ran…</p>
  else if (fixes.isError) body = <p className="text-destructive">Couldn't find the fixes Velrod ran: {fixes.error.message}</p>
  else if (list.length === 0) body = <p className="text-muted-foreground">Velrod ran no fixes on {where}, so only the checks go.</p>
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
                : `Velrod undoes ${plural(undoable.length, 'fix', 'fixes')}, newest first, as root on ${node ? node.name : 'each node'}. Left unticked, the fixes stay, and only the checks go.`}
            </span>
          </label>
        </div>
        {(node ? [node] : cluster.nodes).map((n) => {
          const mine = list.filter((f) => f.nodeId === n.id)
          return mine.length > 0 ? <NodeFixes key={n.id} name={n.name} fixes={mine} undo={undoing} /> : null
        })}
      </>
    )
  }

  return (
    <ConfirmDialog
      label={label}
      title={node ? `Roll back ${node.name}'s checks?` : `Roll back the node checks on ${cluster.name}?`}
      intro={
        node
          ? `Velrod removes ${node.name}'s own checks, as if none ran, so it shows as not checked, ready to check again.`
          : 'Velrod removes every check of these nodes, as if none ran, so the cluster shows as never checked, ready to check again.'
      }
      confirm={undoing ? `Roll back and undo ${plural(undoable.length, 'fix', 'fixes')}` : 'Roll back'}
      destructive
      pending={startCluster.isPending || startNode.isPending}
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
