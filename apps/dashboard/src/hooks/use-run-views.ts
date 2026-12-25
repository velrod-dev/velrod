import { useEffect, useState } from 'react'
import {
  getStreamPrecheckLogsUrl,
  getStreamRollbackLogsUrl,
  getStreamSetupLogsUrl,
  type PrecheckRun,
  type Rollback,
  type SetupRun,
  type UpgradeRun,
} from '@/api/api.gen'
import { displayStatus, useRunLog, type RunStatus } from '@/hooks/use-run-log'
import { useSearchWriter } from '@/hooks/use-search-writer'
import type { LogSearch, LogView } from '@/lib/logs'

const labels: Record<LogView, string> = {
  checks: 'Node checks log',
  setup: 'Setup log',
  upgrade: 'Upgrade log',
  certificates: 'Certificate renewal log',
  gateway: 'Public traffic log',
  rollback: 'Rollback log',
}

// Newest step first, as the log's views list them
const order: LogView[] = ['rollback', 'gateway', 'certificates', 'upgrade', 'setup', 'checks']

const active = (status: RunStatus | undefined) => status === 'queued' || status === 'running'

const noop = () => {}

/**
 * The checks, setup, upgrade, certificate renewal, public traffic and rollback of a page, the cluster's or a node's own,
 * each followed by its log; which of them waits or runs now; and the log the page shows: the latest run's, until the
 * person picks another, which a reload keeps for the runs there were then. A rollback shows while it waits, runs or has
 * failed, until its step runs again; one that's done removed its step. The logs of an upgrade, of a renewal and of a
 * change to how public traffic comes in stream as a setup's does, since each takes the nodes through stages as setup does.
 */
export function useRunViews<R extends Rollback>({
  checks,
  setup,
  upgrade = null,
  certificates = null,
  gateway = null,
  rollback: latestRollback,
  search,
  onEnd,
}: {
  checks: PrecheckRun | null
  setup: SetupRun | null
  upgrade?: UpgradeRun | null
  certificates?: SetupRun | null
  gateway?: SetupRun | null
  rollback: R | null
  search: LogSearch
  // What each run's end changes, for the page to ask again
  onEnd: {
    checks: () => void
    setup: () => void
    upgrade?: () => void
    certificates?: () => void
    gateway?: () => void
    rollback: (end: 'done' | 'failed', rollback: R) => void
  }
}) {
  const since = { checks: checks?.createdAt, setup: setup?.createdAt, upgrade: upgrade?.createdAt }[latestRollback?.step ?? 'checks']
  const rollback =
    latestRollback && latestRollback.status !== 'done' && (!since || Date.parse(latestRollback.createdAt) > Date.parse(since))
      ? latestRollback
      : null
  const logs = {
    checks: useRunLog(checks ? getStreamPrecheckLogsUrl(checks.id) : null, onEnd.checks),
    setup: useRunLog(setup ? getStreamSetupLogsUrl(setup.id) : null, onEnd.setup),
    upgrade: useRunLog(upgrade ? getStreamSetupLogsUrl(upgrade.id) : null, onEnd.upgrade ?? noop),
    certificates: useRunLog(certificates ? getStreamSetupLogsUrl(certificates.id) : null, onEnd.certificates ?? noop),
    gateway: useRunLog(gateway ? getStreamSetupLogsUrl(gateway.id) : null, onEnd.gateway ?? noop),
    rollback: useRunLog(rollback ? getStreamRollbackLogsUrl(rollback.id) : null, (end) => rollback && onEnd.rollback(end, rollback)),
  }
  const runs = { checks, setup, upgrade, certificates, gateway, rollback }
  const status = (view: LogView) => {
    const run = runs[view]
    return run ? displayStatus(run.status, logs[view].status) : undefined
  }

  const present = order.flatMap((view) => {
    const run = runs[view]
    return run ? [{ view, run }] : []
  })
  const views = present.map((p) => p.view)
  const newest = present.reduce<(typeof present)[number] | undefined>(
    (a, b) => (!a || Date.parse(b.run.createdAt) > Date.parse(a.run.createdAt) ? b : a),
    undefined,
  )?.view
  const key = order.map((view) => runs[view]?.id ?? '').join('/')
  const write = useSearchWriter()
  const [picked, setPicked] = useState(() => (search.log ? { view: search.log, runs: key } : undefined))
  const pick = picked?.runs === key && views.includes(picked.view) ? picked.view : undefined
  const view = pick ?? newest
  // The URL forgets a pick that has lapsed, as the page does
  useEffect(() => {
    if (search.log && !pick) write((prev) => ({ ...prev, log: undefined }))
  }, [search.log, pick, write])

  const shown = present.find((p) => p.view === view)
  return {
    rollback,
    logs,
    // The one waiting or running, which the server lets no other start beside
    busy: order.find((view) => active(status(view))),
    newest,
    // The log shown, with what LogPanel needs of it but the page's names and file name
    following: shown
      ? {
          view: shown.view,
          id: shown.run.id,
          panel: {
            search,
            lines: logs[shown.view].lines,
            connection: logs[shown.view].connection,
            status: displayStatus(shown.run.status, logs[shown.view].status),
            start: shown.run.startedAt ?? shown.run.createdAt,
            label: labels[shown.view],
            what: shown.view,
            view:
              views.length > 1
                ? {
                    current: shown.view,
                    options: views,
                    onChange: (v: LogView) => {
                      setPicked({ view: v, runs: key })
                      write((prev) => ({ ...prev, log: v }))
                    },
                  }
                : undefined,
          },
        }
      : undefined,
  }
}
