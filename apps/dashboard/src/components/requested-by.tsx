// What carries who asked for it, as runs and rollbacks do
type Requested = { requestedBy?: string } | null | undefined

/**
 * Who asked for what a row shows: the rollback waiting, running or failed, if there's one, or else the run. Nothing for
 * one from before Velrod recorded it.
 */
export function RequestedBy({ run, rollback }: { run: Requested; rollback?: Requested }) {
  const name = rollback ? rollback.requestedBy : run?.requestedBy
  if (!name) return null
  return (
    <p className="wrap-anywhere">
      {rollback ? 'Rollback requested by ' : 'Requested by '}
      {name}.
    </p>
  )
}
