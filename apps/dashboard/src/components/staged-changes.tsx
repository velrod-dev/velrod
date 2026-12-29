import { ArrowRightIcon, RocketIcon, TriangleAlertIcon, XIcon } from 'lucide-react'
import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode, type Ref } from 'react'
import { useDeployProject, useDiscardChanges, type Project, type Service, type StagedChange } from '@/api/api.gen'
import { ConfirmDialog, modalClass, type ConfirmDialogHandle } from '@/components/confirm-dialog'
import { FormErrors } from '@/components/form-field'
import { Deploy } from '@/components/operate'
import { ServiceIcon } from '@/components/service-icon'
import { Button } from '@/components/ui/button'
import { useRefreshServices } from '@/hooks/use-refresh-services'
import { StagedContext, useStaged, type Discarding } from '@/hooks/use-staged'
import { plural } from '@/lib/clusters'
import { nameList } from '@/lib/format'
import { stagedServices, usersOf } from '@/lib/services'
import { formatCpu, formatMemory } from '@/lib/sizes'
import { changeCount, deployable, deployedOf, describeChange, isNew, stagedLabel, stopsToDeploy } from '@/lib/staged'
import { cn } from '@/lib/utils'

// After what held focus has gone, the canvas takes it
const toCanvas = () => document.getElementById('services-heading')?.focus()

/**
 * Holds what a project's pages do with changes that aren't deployed: deploying them together, listing them, and discarding
 * one, a service's, or all, with the dialogs that ask.
 */
export function StagedChangesProvider({
  project,
  services,
  onNotice,
  children,
}: {
  project: Project
  services: Service[]
  onNotice: (message: string) => void
  children: ReactNode
}) {
  const refresh = useRefreshServices(project.id)
  const { mutate, isPending, error } = useDeployProject()
  const reviewRef = useRef<HTMLDialogElement>(null)
  const confirmRef = useRef<ConfirmDialogHandle>(null)
  // Counted, so asking again for the same change opens the dialog again
  const [asking, setAsking] = useState<Discarding & { n: number }>()
  useEffect(() => {
    if (asking) confirmRef.current?.open()
  }, [asking])
  const discard = useCallback((what: Discarding) => setAsking((a) => ({ ...what, n: (a?.n ?? 0) + 1 })), [])
  const review = useCallback(() => {
    if (reviewRef.current?.open) return
    reviewRef.current?.showModal()
    // React's autoFocus doesn't write the attribute showModal() looks for
    document.getElementById('review-heading')?.focus()
  }, [])

  const start = () => {
    const going = deployable(services)
    if (isPending || going.length === 0) return
    mutate(
      // Those listed, rather than whatever has changes by the time it arrives
      { projectId: project.id, data: { serviceIds: going.map((s) => s.id) } },
      {
        onSuccess: () => {
          for (const s of going) refresh(s.id)
          onNotice(`Deploying ${nameList(going.map((s) => s.name))}.`)
          reviewRef.current?.close()
          toCanvas()
        },
      },
    )
  }

  return (
    <StagedContext value={{ services: stagedServices(services), review, discard, deploy: { start, pending: isPending, error: error?.message } }}>
      {children}
      <ReviewDialog ref={reviewRef} />
      <DiscardDialog
        ref={confirmRef}
        projectId={project.id}
        services={services}
        what={asking ?? {}}
        onDone={(message, left) => {
          onNotice(message)
          // With nothing left to review, or its row gone with the button that asked
          if (left === 0) reviewRef.current?.close()
          if (reviewRef.current?.open) document.getElementById('review-heading')?.focus()
          else if (document.activeElement === document.body) toCanvas()
        }}
      />
    </StagedContext>
  )
}

/** Asks before discarding what it's given, as what's discarded can't be brought back. */
function DiscardDialog({
  ref,
  projectId,
  services,
  what: { service: s, change },
  onDone,
}: {
  ref: Ref<ConfirmDialogHandle>
  projectId: string
  services: Service[]
  what: Discarding
  // With what went, and how many changes are left
  onDone: (message: string, left: number) => void
}) {
  const refresh = useRefreshServices(projectId)
  const discard = useDiscardChanges()
  const staged = stagedServices(services)
  const { title, intro, confirm, done } = useMemo(() => wording(services, s, change), [services, s, change])
  return (
    <ConfirmDialog
      ref={ref}
      title={title}
      intro={intro}
      confirm={confirm}
      destructive
      pendingLabel="Discarding…"
      errorTitle="Nothing was discarded."
      onConfirm={() =>
        discard.mutateAsync({
          projectId,
          data: {
            // Those listed, rather than whatever has changed by the time it arrives
            services: s
              ? [{ serviceId: s.id, changes: (change ? [change] : s.changes).map((c) => c.id) }]
              : staged.map((o) => ({ serviceId: o.id, changes: o.changes.map((c) => c.id) })),
          },
        })
      }
      onDone={(res) => {
        for (const o of s ? [s] : staged) refresh(o.id)
        onDone(done, res.status === 200 ? changeCount(res.data.items) : 1)
      }}
    />
  )
}

// What discarding says of itself: that a service goes for good, or what comes back
function wording(services: Service[], s?: Service, change?: StagedChange) {
  if (!s) {
    const fresh = stagedServices(services).filter(isNew)
    const names = nameList(fresh.map((o) => o.name))
    return {
      title: 'Discard all changes?',
      intro:
        fresh.length === 0
          ? "Every service goes back to the settings and variables it was deployed with. You can't undo this."
          : `${names} ${fresh.length === 1 ? 'was' : 'were'} never deployed, so ${fresh.length === 1 ? 'it goes' : 'they go'}, with ${fresh.length === 1 ? 'its' : 'their'} settings and variables. Any other service goes back to what it was deployed with. You can't undo this.`,
      confirm: 'Discard all changes',
      done: 'Discarded all changes.',
    }
  }
  if (isNew(s)) {
    const users = usersOf(s, services).map((o) => o.name)
    const used = users.length > 0 ? ` ${nameList(users)} can't deploy until ${users.length === 1 ? 'its' : 'their'} variables no longer refer to it.` : ''
    return {
      title: `Discard ${s.name}?`,
      intro: `It was never deployed, so it goes, with its settings and variables.${used} You can't undo this.`,
      confirm: `Discard ${s.name}`,
      done: `Discarded ${s.name}.`,
    }
  }
  const version = `v${deployedOf(s)?.number}`
  if (!change) {
    return {
      title: `Discard ${s.name}'s changes?`,
      intro: `Its settings and variables go back to what ${version} has. You can't undo this.`,
      confirm: 'Discard changes',
      done: `Discarded ${s.name}'s changes.`,
    }
  }
  const { label, from } = describeChange(s, change)
  const back = from !== undefined ? `It goes back to ${from}, as ${version} has it.` : change.kind === 'added' ? 'It goes.' : `It goes back to what ${version} has.`
  return { title: `Discard the change to ${label}?`, intro: `${back} You can't undo this.`, confirm: 'Discard change', done: `Discarded the change to ${s.name}'s ${label}.` }
}

/**
 * The project's changes that aren't deployed, over its canvas: how many, on which services, and what to do with them: look
 * through them, discard them, or deploy them together. Nothing shows while there are none.
 */
export function StagedBar() {
  const { services, review, deploy } = useStaged()
  if (services.length === 0) return null
  const ready = deployable(services)
  const waiting = services.filter((s) => !ready.includes(s))
  const stops = stopsToDeploy(services)
  return (
    <section aria-labelledby="staged-heading" className="flex flex-col gap-3 rounded-lg border px-4 py-3">
      <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-3">
        <div className="flex min-w-0 flex-1 basis-40 flex-col gap-0.5">
          <h2 id="staged-heading" className="text-sm font-medium">
            {plural(changeCount(services), 'change', 'changes')} to deploy
          </h2>
          <p className="text-sm text-pretty wrap-anywhere text-muted-foreground">{nameList(services.map((s) => s.name))}</p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <DiscardAll size="sm" />
          <Button variant="outline" size="sm" onClick={review}>
            Review
          </Button>
          <Deploy>
            <DeployButton size="sm" />
          </Deploy>
        </div>
      </div>
      {waiting.length > 0 ? <Waiting services={waiting} /> : null}
      {stops.length > 0 ? <Stops services={stops} /> : null}
      {deploy.error ? <FormErrors title="Couldn't deploy the changes" errors={[deploy.error]} /> : null}
    </section>
  )
}

// What only another service's change stages goes back with that, so on its own it leaves nothing to discard
function DiscardAll({ size, className }: { size?: 'sm'; className?: string }) {
  const { services, discard } = useStaged()
  if (!services.some((s) => s.changes.length > 0)) return null
  return (
    <Deploy>
      <Button variant="outline" size={size} onClick={() => discard({})} className={className}>
        Discard all…
      </Button>
    </Deploy>
  )
}

// Deploys every change, unless what has changes all waits for its image
function DeployButton({ size }: { size?: 'sm' }) {
  const { services, deploy } = useStaged()
  const nothing = deployable(services).length === 0
  return (
    // Not disabled while it's under way, which would drop focus: a second press waits instead
    <Button size={size} onClick={deploy.start} aria-disabled={deploy.pending || nothing} className="aria-disabled:opacity-50">
      <RocketIcon aria-hidden="true" />
      {deploy.pending ? 'Deploying…' : 'Deploy changes'}
    </Button>
  )
}

const Waiting = ({ services }: { services: Service[] }) => (
  <p className="flex items-start gap-1.5 text-sm text-pretty">
    <TriangleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-warning" />
    <span className="min-w-0 wrap-anywhere">
      {nameList(services.map((s) => s.name))} {services.length === 1 ? 'has' : 'have'} no image yet, so {services.length === 1 ? 'it waits' : 'they wait'} here.
      Add one in {services.length === 1 ? 'its' : 'their'} settings.
    </span>
  </p>
)

// How long deploying stops those with volumes: while what they hold is copied to another node, or else for a moment
const Stops = ({ services }: { services: Service[] }) => {
  const briefly = services.filter((s) => !s.moveTo)
  return (
    <p className="text-sm text-pretty wrap-anywhere text-muted-foreground">
      {[
        ...services.filter((s) => s.moveTo).map((s) => `Deploying stops ${s.name} until its data is copied to ${s.moveTo}.`),
        ...(briefly.length > 0 ? [`Deploying stops ${nameList(briefly.map((s) => s.name))} for a few seconds, as one replica at a time can use a volume.`] : []),
      ].join(' ')}
    </p>
  )
}

/** Every change that isn't deployed, by service, each to discard alone, and then all of them to discard or deploy. */
function ReviewDialog({ ref }: { ref: Ref<HTMLDialogElement> }) {
  const { services, deploy } = useStaged()
  const stops = stopsToDeploy(services)
  return (
    <dialog
      ref={ref}
      aria-labelledby="review-heading"
      // Clicking outside closes it too, where browsers support closedby; Esc does everywhere
      {...({ closedby: 'any' } as object)}
      className={cn(modalClass, 'w-[min(48rem,calc(100%-2rem))]')}
    >
      <header className="flex shrink-0 items-start gap-2 border-b px-5 py-4">
        <div className="flex min-w-0 flex-1 flex-col gap-1">
          <h1 id="review-heading" tabIndex={-1} className="text-base font-medium outline-none">
            {plural(changeCount(services), 'change', 'changes')} to deploy
          </h1>
          <p className="text-pretty text-muted-foreground">
            They deploy together. A service whose variables refer to another starts once that one runs.
          </p>
        </div>
        <form method="dialog">
          <Button type="submit" variant="ghost" size="icon-sm" className="-me-1.5 pointer-coarse:size-10">
            <XIcon aria-hidden="true" />
            <span className="sr-only">Close</span>
          </Button>
        </form>
      </header>
      <div className="scroll-shadow-y min-h-0 flex-1 overflow-y-auto overscroll-contain">
        <ul className="@container flex flex-col gap-3 px-5 py-4">
          {services.map((s) => (
            <StagedService key={s.id} service={s} />
          ))}
        </ul>
      </div>
      <footer className="flex shrink-0 flex-col gap-3 border-t px-5 py-3">
        {stops.length > 0 ? <Stops services={stops} /> : null}
        {deploy.error ? <FormErrors title="Couldn't deploy the changes" errors={[deploy.error]} /> : null}
        <div className="flex flex-wrap justify-end gap-2">
          <DiscardAll className="me-auto" />
          <Deploy>
            <DeployButton />
          </Deploy>
        </div>
      </footer>
    </dialog>
  )
}

type Row = ReturnType<typeof describeChange> & { change?: StagedChange }

// A service with changes: what each is, from what's deployed to what's next, and what keeps it from deploying
function StagedService({ service: s }: { service: Service }) {
  const { discard } = useStaged()
  const fresh = isNew(s)
  const rows: Row[] = fresh ? startsWith(s) : s.changes.map((change) => ({ change, ...describeChange(s, change) }))
  return (
    <li className="rounded-lg border">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-2 px-3 py-2">
        <ServiceIcon service={s} className="size-4 shrink-0 text-muted-foreground" />
        <h2 className="min-w-0 font-medium wrap-anywhere">{s.name}</h2>
        <StagedMark service={s} />
        {s.changes.length > 0 ? (
          <Deploy>
            <Button size="sm" variant="outline" className="ms-auto" onClick={() => discard({ service: s })}>
              Discard…<span className="sr-only"> {fresh ? s.name : `${s.name}'s changes`}</span>
            </Button>
          </Deploy>
        ) : null}
      </div>
      {s.settings.image === '' ? (
        <div className="border-t px-3 py-2">
          <Waiting services={[s]} />
        </div>
      ) : null}
      {s.variablesProblem ? (
        <p className="flex items-start gap-1.5 border-t px-3 py-2 text-pretty">
          <TriangleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-warning" />
          <span className="min-w-0 wrap-anywhere">{s.variablesProblem} Until that's changed, it can't deploy.</span>
        </p>
      ) : null}
      {s.stagedReason ? <p className="border-t px-3 py-2 text-pretty wrap-anywhere text-muted-foreground">{s.stagedReason}</p> : null}
      {rows.length > 0 ? (
        <ul>
          {rows.map((r) => (
            <li key={r.label} className="grid grid-cols-[minmax(0,1fr)_auto] items-start gap-x-3 gap-y-0.5 border-t px-3 py-2 @lg:grid-cols-[minmax(0,11rem)_minmax(0,1fr)_auto]">
              <span className="wrap-anywhere @lg:py-0.5">{r.label}</span>
              <span className="col-start-1 row-start-2 flex min-w-0 flex-wrap items-center gap-x-1.5 wrap-anywhere text-muted-foreground @lg:col-start-2 @lg:row-start-1 @lg:py-0.5">
                {r.from !== undefined ? (
                  <>
                    <span className="sr-only">from</span>
                    <span className="min-w-0">{r.from}</span>
                    <ArrowRightIcon aria-hidden="true" className="size-3.5 shrink-0 rtl:rotate-180" />
                    <span className="sr-only">to</span>
                  </>
                ) : null}
                <span className="min-w-0 text-foreground">{r.to}</span>
              </span>
              {r.change ? (
                <Deploy>
                  <Button
                    size="icon-xs"
                    variant="ghost"
                    className="col-start-2 row-span-2 row-start-1 text-muted-foreground pointer-coarse:size-10 @lg:col-start-3 @lg:row-span-1"
                    onClick={() => discard({ service: s, change: r.change })}
                  >
                    <XIcon aria-hidden="true" />
                    <span className="sr-only">
                      Discard the change to {s.name}'s {r.label}
                    </span>
                  </Button>
                </Deploy>
              ) : null}
            </li>
          ))}
        </ul>
      ) : null}
    </li>
  )
}

// What a new service starts with, in brief
const startsWith = (s: Service): Row[] =>
  [
    { label: 'Image', to: s.settings.image },
    { label: 'Ports', to: s.settings.ports.map((p) => p.number).join(', ') },
    { label: 'Size', to: `${formatCpu(s.settings.cpu)} and ${formatMemory(s.settings.memory)}, ${plural(s.settings.replicas, 'replica', 'replicas')}` },
    { label: s.volumes.length === 1 ? 'Volume' : 'Volumes', to: nameList(s.volumes.map((v) => v.name)) },
  ].filter((r) => r.to !== '')

/** That a service has something to deploy, in a word or two, set apart from how it runs. */
export function StagedMark({ service }: { service: Service }) {
  const label = stagedLabel(service)
  return label ? (
    <span className="shrink-0 rounded-sm bg-foreground px-1.5 py-px text-xs font-medium text-background forced-colors:border">{label}</span>
  ) : null
}

/** What an open service has staged, with what to do about it, above whichever of its tabs shows. */
export function StagedLine({ service: s }: { service: Service }) {
  const { review, discard } = useStaged()
  if (!stagedLabel(s)) return null
  return (
    <span className="flex flex-wrap items-center gap-2 text-sm">
      <StagedMark service={s} />
      {isNew(s) ? <span className="text-muted-foreground">Runs once you deploy the changes.</span> : null}
      <Button size="xs" variant="outline" onClick={review}>
        Review
      </Button>
      {s.changes.length > 0 ? (
        <Deploy>
          <Button size="xs" variant="outline" onClick={() => discard({ service: s })}>
            Discard…
          </Button>
        </Deploy>
      ) : null}
    </span>
  )
}
