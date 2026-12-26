import { useNavigate } from '@tanstack/react-router'
import {
  ActivityIcon,
  BanIcon,
  CirclePlayIcon,
  CircleStopIcon,
  CopyIcon,
  HistoryIcon,
  KeyRoundIcon,
  PanelRightOpenIcon,
  RefreshCwIcon,
  RocketIcon,
  RotateCcwIcon,
  ScrollTextIcon,
  SettingsIcon,
  Trash2Icon,
  type LucideIcon,
} from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { useDeployProject, useRestartService, useStartService, useStopService, type Project, type Service } from '@/api/api.gen'
import { ConfirmDialog, type ConfirmDialogHandle } from '@/components/confirm-dialog'
import { DeleteServiceDialog } from '@/components/delete-service'
import { useCancelDeploy, useDeployRelease } from '@/hooks/use-deploys'
import { useRefreshServices } from '@/hooks/use-refresh-services'
import { privateAddress, releaseOver, replicasText, stopped, type ProjectSearch, type ServiceTab } from '@/lib/services'
import { mountsVolumes } from '@/lib/volumes'

// One thing a menu or a row of buttons does; a group of them reads together, between separators
export type Action = { label: string; icon: LucideIcon; run: () => void; destructive?: boolean; keepOpen?: boolean }

// What asks to be confirmed first, counted, so asking again for the same service opens the dialog again
type Asking = { what: 'stop' | 'delete'; service: Service; n: number }

/**
 * What a service can do: open a tab of it, deploy it, restart, stop or start it, cancel its deploy, copy its address,
 * and delete it, with the dialogs stopping and deleting ask through. Each reports how it went through onNotice.
 */
export function useServiceActions(project: Project, canDeploy: boolean, onNotice: (message: string) => void) {
  const navigate = useNavigate()
  const refresh = useRefreshServices(project.id)
  const reports = { onDone: onNotice, onError: onNotice }
  const redeploy = useDeployRelease(project.id, reports)
  const cancel = useCancelDeploy(project.id, reports)
  const deploy = useDeployProject()
  const restart = useRestartService()
  const stop = useStopService()
  const start = useStartService()
  const dialog = useRef<ConfirmDialogHandle>(null)
  const [asking, setAsking] = useState<Asking>()
  useEffect(() => {
    if (asking) dialog.current?.open()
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
    ...(canDeploy ? [{ label: 'Settings', icon: SettingsIcon, run: () => show(s, 'settings') }] : []),
  ]

  // Deploying its changes, or its live release again
  const deploys = (s: Service): Action[] => {
    const live = s.live
    if (!changes(s)) return []
    return [
      ...(s.staged
        ? [
            {
              label: 'Deploy changes',
              icon: RocketIcon,
              run: () =>
                void report(
                  s,
                  deploy.mutateAsync({ projectId: project.id, data: { serviceIds: [s.id] } }),
                  `Deploying ${s.name}'s changes.`,
                  `Couldn't deploy ${s.name}`,
                ),
            },
          ]
        : []),
      ...(live ? [{ label: `Deploy v${live.number} again`, icon: RotateCcwIcon, run: () => redeploy.start(s, live) }] : []),
    ]
  }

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
      {
        label: 'Restart',
        icon: RefreshCwIcon,
        run: () =>
          void report(
            s,
            restart.mutateAsync({ serviceId: s.id }),
            mountsVolumes(s) ? `Restarting ${s.name}, which stops it for a few seconds.` : `Restarting ${s.name}: new replicas take over as each is ready.`,
            `Couldn't restart ${s.name}`,
          ),
      },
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

  // The groups a menu shows, before Move, and deleting, after it
  const of = (s: Service): Action[][] => [tabs(s), [...deploys(s), ...operations(s)], copy(s)]
  const removal = (s: Service): Action[][] =>
    changes(s) ? [[{ label: `Delete ${s.name}…`, icon: Trash2Icon, destructive: true, run: () => ask('delete', s) }]] : []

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

  return { of, operations, removal, dialogs }
}
