import { useNavigate } from '@tanstack/react-router'
import {
  ActivityIcon,
  BanIcon,
  CirclePlayIcon,
  CircleStopIcon,
  CopyIcon,
  HardDriveIcon,
  HistoryIcon,
  KeyRoundIcon,
  ListChecksIcon,
  PanelRightOpenIcon,
  PlusIcon,
  RefreshCwIcon,
  RotateCcwIcon,
  ScrollTextIcon,
  SettingsIcon,
  Trash2Icon,
  Undo2Icon,
  type LucideIcon,
} from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { useRestartService, useStartService, useStopService, type Project, type Service } from '@/api/api.gen'
import { ConfirmDialog, type ConfirmDialogHandle } from '@/components/confirm-dialog'
import { DeleteServiceDialog } from '@/components/delete-service'
import { AddVolume } from '@/components/volume-dialogs'
import { useCancelDeploy, useDeployRelease } from '@/hooks/use-deploys'
import { useRefreshServices } from '@/hooks/use-refresh-services'
import { useStaged } from '@/hooks/use-staged'
import { privateAddress, releaseOver, replicasText, stopped, type ProjectSearch, type ServiceTab } from '@/lib/services'
import { maxVolumes, mountsVolumes } from '@/lib/volumes'

// One thing a menu or a row of buttons does; a group of them reads together, between separators
export type Action = {
  label: string
  icon: LucideIcon
  run: () => void
  destructive?: boolean
  // Why it does nothing for now, though it's listed
  unavailable?: string
}

// What asks to be confirmed first, counted, so asking again for the same service opens the dialog again
type Asking = { what: 'stop' | 'delete' | 'volume'; service: Service; n: number }

/**
 * What a service can do: open a tab of it, review or discard its changes, deploy it again, restart, stop or start it, cancel
 * its deploy, add a volume to it, copy its address, and delete it, with the dialogs that ask first. Each reports how it went
 * through onNotice.
 */
export function useServiceActions(project: Project, canDeploy: boolean, onNotice: (message: string) => void) {
  const navigate = useNavigate()
  const refresh = useRefreshServices(project.id)
  const reports = { onDone: onNotice, onError: onNotice }
  const redeploy = useDeployRelease(project.id, reports)
  const cancel = useCancelDeploy(project.id, reports)
  const staged = useStaged()
  const restart = useRestartService()
  const stop = useStopService()
  const start = useStartService()
  const dialog = useRef<ConfirmDialogHandle>(null)
  const [asking, setAsking] = useState<Asking>()
  useEffect(() => {
    if (!asking) return
    // Once this render is done, as a dialog may draw its fields as it opens, to start on the first
    const timer = window.setTimeout(() => dialog.current?.open())
    return () => window.clearTimeout(timer)
  }, [asking])
  const ask = (what: Asking['what'], service: Service) => setAsking((a) => ({ what, service, n: (a?.n ?? 0) + 1 }))

  const show = (s: Service, tab?: ServiceTab) =>
    void navigate({
      to: '/projects/$projectId',
      params: { projectId: project.id },
      search: (prev: ProjectSearch) => ({ ...prev, add: undefined, service: s.id, tab, release: undefined }),
    })
  const changes = (s: Service) => canDeploy && !project.deleting && !s.deleting
  // Runs a request about the service, then says how it went
  const report = <T,>(s: Service, work: Promise<T>, done: string, failed: string) =>
    work.then(
      () => {
        refresh(s.id)
        onNotice(done)
      },
      (e: Error) => onNotice(`${failed}: ${e.message}`),
    )

  const tabs = (s: Service): Action[] => [
    { label: 'Open', icon: PanelRightOpenIcon, run: () => show(s) },
    { label: 'Releases', icon: HistoryIcon, run: () => show(s, 'releases') },
    { label: 'Metrics', icon: ActivityIcon, run: () => show(s, 'metrics') },
    { label: 'Logs', icon: ScrollTextIcon, run: () => show(s, 'logs') },
    { label: 'Variables', icon: KeyRoundIcon, run: () => show(s, 'variables') },
    { label: 'Volumes', icon: HardDriveIcon, run: () => show(s, 'volumes') },
    ...(canDeploy ? [{ label: 'Settings', icon: SettingsIcon, run: () => show(s, 'settings') }] : []),
  ]

  // What's staged goes out with the project's other changes, so with any, its live release goes again as it is. With none, its
  // image's tag is read again, for a newer one
  const redeploys = (s: Service) => redeploy.start(s, s.staged ? s.live : undefined)

  // Its changes, which deploy with the project's others, or its live release again
  const deploys = (s: Service): Action[] => {
    if (!changes(s)) return []
    return [
      ...(s.staged ? [{ label: 'Review changes', icon: ListChecksIcon, run: staged.review }] : []),
      ...(s.changes.length > 0 ? [{ label: 'Discard changes…', icon: Undo2Icon, run: () => staged.discard({ service: s }) }] : []),
      ...(s.live ? [{ label: 'Redeploy', icon: RotateCcwIcon, run: () => redeploys(s) }] : []),
    ]
  }

  const restarts = (s: Service) =>
    void report(
      s,
      restart.mutateAsync({ serviceId: s.id }),
      mountsVolumes(s) ? `Restarting ${s.name}, which stops it for a few seconds.` : `Restarting ${s.name}: new replicas take over as each is ready.`,
      `Couldn't restart ${s.name}`,
    )

  /**
   * What runs of it: cancelling a deploy on its way, or, with none, restarting or stopping its live release's replicas,
   * or starting them once stopped. A live release that runs none has nothing to stop or start.
   */
  const operations = (s: Service): Action[] => {
    if (!changes(s)) return []
    const { live, latest } = s
    if (latest && !releaseOver(latest)) {
      return latest.cancelledBy
        ? []
        : [{ label: `Cancel v${latest.number}'s deploy`, icon: BanIcon, run: () => cancel.start(s, latest) }]
    }
    if (!live) return []
    if (s.stopped) {
      return [
        {
          label: 'Start',
          icon: CirclePlayIcon,
          run: () =>
            void report(
              s,
              start.mutateAsync({ serviceId: s.id }),
              `Starting ${replicasText(live.settings.replicas)} of ${s.name}.`,
              `Couldn't start ${s.name}`,
            ),
        },
      ]
    }
    if (stopped(s)) return []
    return [
      { label: 'Restart', icon: RefreshCwIcon, run: () => restarts(s) },
      { label: 'Stop…', icon: CircleStopIcon, run: () => ask('stop', s) },
    ]
  }

  const copy = (s: Service): Action[] => {
    const address = privateAddress(s)
    return address
      ? [
          {
            label: 'Copy private address',
            icon: CopyIcon,
            run: () =>
              void navigator.clipboard.writeText(address).then(
                () => onNotice(`Copied ${address}.`),
                () => onNotice(`Couldn't copy ${address}: the browser didn't allow it.`),
              ),
          },
        ]
      : []
  }

  const volume = (s: Service): Action[] =>
    changes(s) && s.volumes.length < maxVolumes ? [{ label: 'Add volume…', icon: PlusIcon, run: () => ask('volume', s) }] : []
  const removal = (s: Service): Action[] =>
    changes(s) ? [{ label: `Delete ${s.name}…`, icon: Trash2Icon, destructive: true, run: () => ask('delete', s) }] : []

  // Everything, in the groups a menu shows
  const of = (s: Service): Action[][] => [tabs(s), [...deploys(s), ...operations(s)], [...volume(s), ...copy(s)], removal(s)]

  const target = asking?.service
  const dialogs =
    target && asking.what === 'stop' ? (
      <ConfirmDialog
        ref={dialog}
        title={`Stop ${target.name}?`}
        intro={`Its replicas stop, so nothing reaches ${target.hostname} until you start it, or deploy it again. Its settings, variables and releases stay.`}
        confirm={`Stop ${target.name}`}
        pendingLabel="Stopping…"
        errorTitle={`Velrod didn't stop ${target.name}.`}
        onConfirm={() => stop.mutateAsync({ serviceId: target.id })}
        onDone={() => {
          refresh(target.id)
          onNotice(`Stopped ${target.name}.`)
        }}
      />
    ) : target && asking.what === 'volume' ? (
      <AddVolume
        ref={dialog}
        service={target}
        onAdded={() => {
          refresh(target.id)
          onNotice(`Added a volume to ${target.name}. It's mounted once you deploy the changes.`)
        }}
      />
    ) : target ? (
      <DeleteServiceDialog
        ref={dialog}
        service={target}
        onDeleted={() => {
          onNotice(`Deleting ${target.name}.`)
          document.getElementById('services-heading')?.focus()
        }}
      />
    ) : null

  return { of, operations, restart: restarts, redeploy: redeploys, dialogs }
}
