import { useQueryClient } from '@tanstack/react-query'
import { CircleCheckIcon, CircleDashedIcon, CircleXIcon, ClockIcon, LoaderCircleIcon, TriangleAlertIcon } from 'lucide-react'
import { useEffect, useRef, useState, type ReactNode } from 'react'
import { getGetNodeQueryKey, useStartNodePrecheck, type Cluster, type Node, type PrecheckRun, type Rollback } from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'
import { FormErrors } from '@/components/form-field'
import { Operate } from '@/components/operate'
import { RequestedBy } from '@/components/requested-by'
import { ResolveIssues } from '@/components/resolve-issues'
import { RollBackChecks } from '@/components/rollback-checks'
import { StatusRow } from '@/components/status-row'
import { Button } from '@/components/ui/button'
import { useAllowed } from '@/hooks/use-allowed'
import type { RunStatus } from '@/hooks/use-run-log'
import { plural } from '@/lib/clusters'
import { duration, finishedFormat } from '@/lib/format'
import { isFinished, issuesByNode, latestNodePrecheckQuery, tally } from '@/lib/prechecks'
import { latestNodeRollbackQuery } from '@/lib/rollbacks'
import { nodeScope } from '@/lib/run-scope'
import { noError } from '@/lib/states'

// Starting a check, or noticing one already started, both end on the run the API is working
function useCheckNode(node: Node, onStarted: () => void) {
  const queryClient = useQueryClient()
  const start = useStartNodePrecheck()
  const [error, setError] = useState<string>()
  const { queryKey } = latestNodePrecheckQuery(node.id)

  const checkNode = () => {
    setError(undefined)
    start.mutate(
      { nodeId: node.id },
      {
        onSuccess: (res) => {
          onStarted()
          queryClient.setQueryData(queryKey, successData(res))
          void queryClient.invalidateQueries({ queryKey: getGetNodeQueryKey(node.id) })
        },
        onError: (err) => {
          if (err instanceof ApiError && err.status === 409) {
            void queryClient.invalidateQueries({ queryKey })
            void queryClient.invalidateQueries({ queryKey: latestNodeRollbackQuery(node.id).queryKey })
            void queryClient.invalidateQueries({ queryKey: getGetNodeQueryKey(node.id) })
            // One already running is followed instead; anything else stands in the way, and says what
            if (err.problem?.title === 'Already checking') return onStarted()
          }
          setError(err.message)
        },
      },
    )
  }
  return { checkNode, pending: start.isPending, error }
}

export function NotChecked({ node, cluster, onStarted }: { node: Node; cluster: Cluster; onStarted: () => void }) {
  const { checkNode, pending, error } = useCheckNode(node, onStarted)
  return (
    <div className="flex flex-col items-start gap-3 border-b px-4 py-3">
      <h2 className="flex items-center gap-1.5 text-sm font-medium">
        <CircleDashedIcon aria-hidden="true" className="size-4 text-muted-foreground" />
        Not checked
      </h2>
      <p className="text-sm text-muted-foreground">
        Velrod logs in to {node.name} over SSH and checks everything joining {cluster.name} needs, then compares it with{' '}
        {cluster.name}'s other nodes, so it isn't a clone of one. The checks only read: they change nothing.
      </p>
      <Operate>
        <Button type="button" onClick={checkNode} disabled={pending}>
          {pending ? 'Starting…' : 'Check node'}
        </Button>
      </Operate>
      <FormErrors title="Couldn't start the checks." errors={error ? [error] : []} />
    </div>
  )
}

export function NodeChecksStatus({
  node,
  cluster,
  run,
  status,
  rollback,
  rollbackStatus,
  locked,
  focus,
  onStarted,
}: {
  node: Node
  cluster: Cluster
  run: PrecheckRun
  status: RunStatus
  // A rollback of the node's checks waiting, running or failed; one that's done removed the checks with it
  rollback: Rollback | null
  rollbackStatus: RunStatus | undefined
  // Why the node isn't checked or fixed now, while a setup runs or stands
  locked: string | undefined
  // Moves focus to the row each time it changes, as useStarted counts
  focus: number
  onStarted: () => void
}) {
  const { checkNode, pending, error } = useCheckNode(node, onStarted)
  const operate = useAllowed('operate')
  const [open, setOpen] = useState(true)
  // Takes focus when a run starts from a button that then goes away
  const summaryRef = useRef<HTMLElement>(null)
  useEffect(() => {
    if (focus) summaryRef.current?.focus()
  }, [focus])

  const totals = tally(run.nodes.flatMap((n) => n.results))
  let icon: ReactNode
  let title: string
  let text: string
  if (rollback && rollbackStatus === 'queued') {
    icon = <ClockIcon aria-hidden="true" className="size-4 text-muted-foreground" />
    title = 'Waiting for the worker'
    text = "The rollback starts once Velrod's worker picks it up. If it doesn't, make sure velrod worker is running."
  } else if (rollback && rollbackStatus === 'running') {
    icon = <LoaderCircleIcon aria-hidden="true" className="size-4 text-muted-foreground motion-safe:animate-spin" />
    title = rollback.undoFixes ? `Undoing the fixes on ${node.name}` : 'Rolling the checks back'
    text = rollback.undoFixes
      ? 'Velrod undoes the fixes it ran, newest first, and the log shows each one. Once they are, the checks are removed, as if they never ran.'
      : 'Velrod removes the checks, as if they never ran, and keeps the fixes it ran.'
  } else if (rollback && rollbackStatus === 'failed') {
    icon = <CircleXIcon aria-hidden="true" className="size-4 text-destructive" />
    title = "The checks aren't rolled back"
    text = `${rollback.error ?? noError} The log says which fix couldn't be undone, and why. Fix that, then roll back again: it picks up where it stopped.`
  } else if (status === 'queued') {
    icon = <ClockIcon aria-hidden="true" className="size-4 text-muted-foreground" />
    title = 'Waiting for the worker'
    text = "The checks start once Velrod's worker picks them up. If they don't, make sure velrod worker is running."
  } else if (status === 'running' && run.fixes.length > 0) {
    icon = <LoaderCircleIcon aria-hidden="true" className="size-4 text-muted-foreground motion-safe:animate-spin" />
    title = `Running ${plural(run.fixes.length, 'fix', 'fixes')}, then checking ${node.name}`
    text = 'Velrod runs the fixes you allowed as root, waits for the node to come back if it restarts, then checks it again. A restart takes a minute or so.'
  } else if (status === 'running') {
    icon = <LoaderCircleIcon aria-hidden="true" className="size-4 text-muted-foreground motion-safe:animate-spin" />
    title = `Checking ${node.name}`
    text = `Velrod checks it, and reads ${cluster.name}'s other nodes, changing nothing, to compare it with them. A node that doesn't answer takes up to 15 seconds to give up on.`
  } else if (status === 'failed') {
    icon = <CircleXIcon aria-hidden="true" className="size-4 text-destructive" />
    title = "The checks couldn't run"
    text = run.error ?? 'The checks stopped before checking the node, without an error message.'
  } else if (totals.failed > 0) {
    icon = <CircleXIcon aria-hidden="true" className="size-4 text-destructive" />
    title = `${node.name} needs fixing`
    // A viewer has no Resolve issues, so the log is where they read what failed
    text = operate
      ? 'Resolve issues lists what to fix, and runs the fixes Velrod has once you allow them, then checks again.'
      : 'The log says what failed. An operator or admin can fix it, then check again.'
  } else if (totals.warnings > 0) {
    icon = <TriangleAlertIcon aria-hidden="true" className="size-4 text-warning" />
    title = 'Ready, with warnings'
    text = `Nothing keeps ${node.name} from joining ${cluster.name}, but read the warnings in ${operate ? 'Resolve issues' : 'the log'}: they say what to look at, or what setup will change.`
  } else {
    icon = <CircleCheckIcon aria-hidden="true" className="size-4 text-success" />
    title = 'All checks passed'
    // Once setup has started, the checks are what it went on
    text = locked ? `They found nothing to keep ${node.name} from joining ${cluster.name}.` : `${node.name} is ready to join ${cluster.name}.`
  }

  const issues = status === 'done' ? issuesByNode(cluster, run) : []
  const scope = nodeScope(node)
  const rollingBack = rollbackStatus === 'queued' || rollbackStatus === 'running'
  const actions = isFinished(status) && !rollingBack && !locked
  const rollBack = rollbackStatus === 'failed' ? 'Roll back again' : 'Roll back'

  return (
    <StatusRow
      label="Node checks"
      icon={icon}
      title={title}
      open={open}
      onOpenChange={setOpen}
      summaryRef={summaryRef}
      actions={
        actions ? (
          <>
            <RollBackChecks cluster={cluster} scope={scope} label={rollBack} onStarted={onStarted} />
            {issues.length > 0 ? (
              <ResolveIssues scope={scope} run={run} nodes={issues} onStarted={onStarted} />
            ) : null}
            <Operate>
              <Button type="button" size="sm" variant="outline" onClick={checkNode} disabled={pending}>
                {pending ? 'Starting…' : 'Check again'}
              </Button>
            </Operate>
          </>
        ) : undefined
      }
      error={error ? <FormErrors title="Couldn't start the checks." errors={[error]} /> : undefined}
    >
      <div className="flex flex-col gap-0.5 text-sm text-muted-foreground">
        <p>{text}</p>
        {status === 'done' && run.startedAt && run.finishedAt ? (
          <p>
            {run.fixes.length > 0 ? `Ran ${plural(run.fixes.length, 'fix', 'fixes')}, then checked ` : 'Checked '}
            <time dateTime={run.finishedAt}>{finishedFormat.format(new Date(run.finishedAt))}</time>, in{' '}
            {duration(run.startedAt, run.finishedAt)}.
          </p>
        ) : null}
        <RequestedBy run={run} rollback={rollback} />
        {locked ? <p>{locked}</p> : null}
      </div>
    </StatusRow>
  )
}
