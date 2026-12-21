import { useQueryClient } from '@tanstack/react-query'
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
import {
  getGetServiceQueryKey,
  getListAllServicesQueryKey,
  getListReleasesQueryKey,
  getListServiceEventsQueryKey,
  getListServicesQueryKey,
  useCancelRelease,
  useCreateRelease,
  useDeleteService,
  useDeployProject,
  useRestartService,
  useStartService,
  useStopService,
  type Project,
  type Release,
  type Service,
} from '@/api/api.gen'
import { ConfirmDialog, type ConfirmDialogHandle } from '@/components/confirm-dialog'
import { privateAddress, releaseOver, replicasText, stopped, type ProjectSearch, type ServiceTab } from '@/lib/services'

// One thing a menu or a row of buttons does; a group of them reads together, between separators
export type Action = { label: string; icon: LucideIcon; run: () => void; destructive?: boolean; keepOpen?: boolean }

// What asks to be confirmed first, counted, so asking again for the same service opens the dialog again
type Asking = { what: 'stop' | 'delete'; service: Service; n: number }

/**
 * What a service can do: open a tab of it, deploy it, restart, stop or start it, cancel its deploy, copy its address,
 * and delete it, with the dialogs stopping and deleting ask through. Each reports how it went through onNotice.
 */
export function useServiceActions(project: Project, canDeploy: boolean, onNotice: (message: string) => void) {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const deploy = useDeployProject()
  const redeploy = useCreateRelease()
  const restart = useRestartService()
  const stop = useStopService()
  const start = useStartService()
  const cancel = useCancelRelease()
  const remove = useDeleteService()
  const dialog = useRef<ConfirmDialogHandle>(null)
  const [asking, setAsking] = useState<Asking>()
  useEffect(() => {
    if (asking) dialog.current?.open()
  }, [asking])
  const ask = (what: Asking['what'], service: Service) => setAsking((a) => ({ what, service, n: (a?.n ?? 0) + 1 }))

  const show = (s: Service, tab?: ServiceTab, release?: string) =>
    void navigate({
      to: '/projects/$projectId',
      params: { projectId: project.id },
      search: (prev: ProjectSearch) => ({ ...prev, add: undefined, service: s.id, tab, release }),
    })
  const refresh = (s: Service) => {
    for (const queryKey of [
      getListServicesQueryKey(project.id),
      getListAllServicesQueryKey(),
      getGetServiceQueryKey(s.id),
      getListReleasesQueryKey(s.id),
      getListServiceEventsQueryKey(s.id),
    ]) {
      void queryClient.invalidateQueries({ queryKey })
    }
  }
  const changes = (s: Service) => canDeploy && !project.deleting && !s.deleting
  // Runs a request about the service, then says how it went
  const report = <T,>(s: Service, work: Promise<T>, done: string, failed: string) =>
    work.then(
      () => {
        refresh(s)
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
      ...(live
        ? [
            {
              label: `Deploy v${live.number} again`,
              icon: RotateCcwIcon,
              run: () =>
                redeploy.mutate(
                  { serviceId: s.id, data: { redeployOf: live.id } },
                  {
                    onSuccess: (res) => {
                      const release = res.data as Release
                      refresh(s)
                      onNotice(`Deploying v${release.number} of ${s.name}, with v${live.number}'s settings and image.`)
                      show(s, 'releases', release.id)
                    },
                    onError: (e) => onNotice(`Couldn't deploy ${s.name}: ${e.message}`),
                  },
                ),
            },
          ]
        : []),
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
        : [
            {
              label: `Cancel v${latest.number}'s deploy`,
              icon: BanIcon,
              run: () =>
                void report(
                  s,
                  cancel.mutateAsync({ releaseId: latest.id }),
                  latest.status === 'queued'
                    ? `Cancelled v${latest.number} of ${s.name}.`
                    : `Cancelling v${latest.number} of ${s.name}: it stops at its next step and goes back to what ran before.`,
                  `Couldn't cancel v${latest.number} of ${s.name}`,
                ),
            },
          ]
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
            `Restarting ${s.name}: new replicas take over as each is ready.`,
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
          refresh(target)
          onNotice(`Stopped ${target.name}.`)
        }}
      />
    ) : target ? (
      <ConfirmDialog
        ref={dialog}
        title={`Delete ${target.name}?`}
        intro={`Its replicas stop at once, and the project's other services can no longer reach ${target.hostname}. Its settings, variables and releases go too. It can't be undone.`}
        confirm={`Delete ${target.name}`}
        pendingLabel="Deleting…"
        destructive
        errorTitle={`Velrod didn't delete ${target.name}.`}
        onConfirm={() => remove.mutateAsync({ serviceId: target.id })}
        onDone={() => {
          refresh(target)
          onNotice(`Deleting ${target.name}.`)
          document.getElementById('services-heading')?.focus()
        }}
      />
    ) : null

  return { of, operations, removal, dialogs }
}
