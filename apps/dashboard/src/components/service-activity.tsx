import { useQuery, useQueryClient } from '@tanstack/react-query'
import {
  BanIcon,
  CirclePlayIcon,
  CircleStopIcon,
  CircleXIcon,
  RefreshCwIcon,
  RocketIcon,
  TriangleAlertIcon,
  XIcon,
  type LucideIcon,
} from 'lucide-react'
import { useRef, useState } from 'react'
import { useClearServiceEvents, useDeleteServiceEvent, type Service, type ServiceEvent, type ServiceEventKind } from '@/api/api.gen'
import { ConfirmDialog, type ConfirmDialogHandle } from '@/components/confirm-dialog'
import { Notice } from '@/components/notice'
import { Button } from '@/components/ui/button'
import { useAllowed } from '@/hooks/use-allowed'
import { dayFormat, finishedFormat, startOfDay } from '@/lib/format'
import { useLiveUpdates } from '@/lib/metrics'
import { serviceEventsQuery } from '@/lib/services'
import { cn } from '@/lib/utils'

// What each kind is called, before what it says of itself, and whether something went wrong
const kinds: Record<ServiceEventKind, { title: string; icon: LucideIcon; trouble?: boolean }> = {
  deployed: { title: 'Deployed', icon: RocketIcon },
  deploy_failed: { title: 'Deploy failed', icon: CircleXIcon, trouble: true },
  deploy_cancelled: { title: 'Deploy cancelled', icon: BanIcon },
  restarted: { title: 'Restarted', icon: RefreshCwIcon },
  stopped: { title: 'Stopped', icon: CircleStopIcon },
  started: { title: 'Started', icon: CirclePlayIcon },
  replica_crashed: { title: 'Replica crashed', icon: TriangleAlertIcon, trouble: true },
  replica_out_of_memory: { title: 'Replica ran out of memory', icon: TriangleAlertIcon, trouble: true },
}

const clock = new Intl.DateTimeFormat(undefined, { timeStyle: 'short' })

// The day a time is on, as "Today", "Yesterday" or its date
function dayOf(at: string) {
  const days = Math.round((startOfDay(Date.now()) - startOfDay(at)) / 86_400_000)
  return days === 0 ? 'Today' : days === 1 ? 'Yesterday' : dayFormat.format(new Date(at))
}

const entryId = (id: string) => `activity-${id}`

/**
 * What happened to the service lately, by day, newest first: what people did, how its deploys ended, and replicas that
 * stopped. Whoever may deploy can delete any of it, or all.
 */
export function ServiceActivity({ service }: { service: Service }) {
  const queryClient = useQueryClient()
  const canDelete = useAllowed('deploy') && !service.deleting
  const query = serviceEventsQuery(service.id)
  const { data: events, isError } = useQuery({ ...query, ...useLiveUpdates() })
  const remove = useDeleteServiceEvent()
  const clear = useClearServiceEvents()
  const [notice, setNotice] = useState('')
  const headingRef = useRef<HTMLHeadingElement>(null)

  // At once, and then as the server has them
  const now = (left: ServiceEvent[]) => {
    queryClient.setQueryData(query.queryKey, left)
    void queryClient.invalidateQueries({ queryKey: query.queryKey })
  }
  // The entry to delete, whose dialog asks first
  const [asked, setAsked] = useState<ServiceEvent>()
  const deleteRef = useRef<ConfirmDialogHandle>(null)
  const ask = (e: ServiceEvent) => {
    setAsked(e)
    deleteRef.current?.open()
  }
  const dropped = (e: ServiceEvent) => {
    const list = events ?? []
    const at = list.findIndex((o) => o.id === e.id)
    const next = list[at + 1] ?? list[at - 1]
    now(list.filter((o) => o.id !== e.id))
    setNotice(`Deleted "${kinds[e.kind].title}" from the activity.`)
    // Its button goes, so focus moves to the next one's, for deleting several in a row
    requestAnimationFrame(() => (document.getElementById(next ? entryId(next.id) : '') ?? headingRef.current)?.focus())
  }

  const days = new Map<string, ServiceEvent[]>()
  for (const e of events ?? []) days.set(dayOf(e.at), [...(days.get(dayOf(e.at)) ?? []), e])
  return (
    <section aria-labelledby="activity-heading" className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 id="activity-heading" ref={headingRef} tabIndex={-1} className="text-sm font-medium outline-none">
          Activity
        </h3>
        {canDelete && events?.length ? (
          <ConfirmDialog
            label="Clear all…"
            title={`Clear ${service.name}'s activity?`}
            intro="Clears the list for everyone. You can't undo this."
            confirm="Clear all"
            pendingLabel="Clearing…"
            destructive
            errorTitle="Nothing was deleted."
            onConfirm={() => clear.mutateAsync({ serviceId: service.id })}
            onDone={() => {
              now([])
              setNotice('Cleared the activity.')
              headingRef.current?.focus()
            }}
          />
        ) : null}
      </div>
      <Notice message={notice} />
      <ConfirmDialog
        ref={deleteRef}
        title={asked ? `Delete "${kinds[asked.kind].title}"?` : ''}
        intro="Deletes the entry for everyone. You can't undo this."
        confirm="Delete entry"
        pendingLabel="Deleting…"
        destructive
        errorTitle="It wasn't deleted."
        onConfirm={() => asked && remove.mutateAsync({ serviceId: service.id, eventId: asked.id })}
        onDone={() => asked && dropped(asked)}
      />
      {isError ? (
        <p className="text-sm text-muted-foreground">Velrod couldn't load what happened. It tries again in a few seconds.</p>
      ) : !events ? (
        <p className="text-sm text-muted-foreground">Loading what happened…</p>
      ) : events.length === 0 ? (
        <p className="text-sm text-pretty text-muted-foreground">Nothing yet. Deploys, restarts, stops and replicas that stop on their own show here, for 30 days.</p>
      ) : (
        [...days].map(([day, list]) => (
          <div key={day} className="flex flex-col gap-1.5">
            <h4 className="text-xs font-medium text-muted-foreground">{day}</h4>
            <ul className="flex flex-col rounded-lg border">
              {list.map((e) => (
                <Entry key={e.id} event={e} onDelete={canDelete ? () => ask(e) : undefined} />
              ))}
            </ul>
          </div>
        ))
      )}
    </section>
  )
}

function Entry({ event: e, onDelete }: { event: ServiceEvent; onDelete?: () => void }) {
  const { title, icon: Icon, trouble } = kinds[e.kind]
  // What says no more than the title does isn't said twice
  const said = e.message === `Deployed v${e.release}.` ? undefined : e.message
  return (
    <li className="flex items-start gap-3 border-b px-3 py-2.5 text-sm last:border-b-0">
      <Icon aria-hidden="true" className={cn('mt-0.5 size-4 shrink-0', trouble ? 'text-destructive' : 'text-muted-foreground')} />
      <div className="flex min-w-0 flex-1 flex-col gap-0.5">
        <p className="font-medium">
          {title}
          {e.release ? <span className="tabular-nums"> v{e.release}</span> : null}
        </p>
        {said ? <p className="text-pretty wrap-anywhere">{said}</p> : null}
        <p className="text-xs text-muted-foreground">
          <time dateTime={e.at} title={finishedFormat.format(new Date(e.at))}>
            {clock.format(new Date(e.at))}
          </time>
          {e.actor ? ` by ${e.actor}` : null}
        </p>
      </div>
      {onDelete ? (
        <Button id={entryId(e.id)} type="button" variant="ghost" size="icon-sm" className="-me-1 text-muted-foreground pointer-coarse:size-10" onClick={onDelete}>
          <XIcon aria-hidden="true" />
          <span className="sr-only">
            Delete "{title}" at {clock.format(new Date(e.at))}…
          </span>
        </Button>
      ) : null}
    </li>
  )
}
