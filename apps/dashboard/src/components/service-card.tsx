import { Link } from '@tanstack/react-router'
import { useReactFlow, type NodeProps } from '@xyflow/react'
import { EllipsisIcon, HardDriveIcon } from 'lucide-react'
import type { FocusEvent, ReactNode, SyntheticEvent } from 'react'
import type { Domain, Service, ServicePosition } from '@/api/api.gen'
import { ActionItems } from '@/components/action-items'
import { ServiceIcon } from '@/components/service-icon'
import { LinkAnchors } from '@/components/service-links'
import { StagedMark } from '@/components/staged-changes'
import { StateBadge, ToneIcon } from '@/components/state-badge'
import { Button } from '@/components/ui/button'
import { DropdownMenu, DropdownMenuContent, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { useCanvas } from '@/hooks/use-canvas'
import { bucketHolds } from '@/lib/buckets'
import { cardHeight, cardWidth, heightWith, volumeRow, volumeRows, type CardNode } from '@/lib/canvas'
import { plural } from '@/lib/clusters'
import { domainState, domainUrl } from '@/lib/domains'
import { nameList } from '@/lib/format'
import { privateAddress, releaseSummary, runningSettings, serviceState, shortImage, stopped, type ProjectSearch } from '@/lib/services'
import type { Tone } from '@/lib/states'
import { focusRing, textLink } from '@/lib/styles'
import { cn } from '@/lib/utils'
import { heldBy, volumeSection, whereIs } from '@/lib/volumes'

// Keeps a card in view as focus reaches something on it. Where it is comes from the flow, not the page: the browser
// scrolls what gets focus into view itself, which the flow then undoes
function useFollowFocus(position: ServicePosition, height: number) {
  const { setCenter, getViewport } = useReactFlow()
  return (event: FocusEvent<HTMLElement>) => {
    const pane = event.currentTarget.closest('.react-flow')
    if (!pane) return
    const { x, y, zoom } = getViewport()
    const left = position.x * zoom + x
    const top = position.y * zoom + y
    const inView = left >= 0 && top >= 0 && left + cardWidth * zoom <= pane.clientWidth && top + height * zoom <= pane.clientHeight
    if (!inView) void setCenter(position.x + cardWidth / 2, position.y + height / 2, { zoom })
  }
}

// A band of the state's tone down a card's side, which the badge on it says in words
const toneBand: Record<Tone, string> = {
  ok: 'bg-success',
  warning: 'bg-warning',
  bad: 'bg-destructive',
  busy: 'bg-muted-foreground',
  idle: 'bg-border',
}

/** A service's card: its tone down its side, its icon, name and menu, then how it runs, with its volumes below it. */
export function ServiceCard({ data, positionAbsoluteX, positionAbsoluteY }: NodeProps<CardNode>) {
  const canvas = useCanvas()
  const s = data.service
  const state = serviceState(s)
  const address = privateAddress(s)
  const { image } = runningSettings(s)
  const isOpen = canvas.open === s.id
  const follow = useFollowFocus({ x: positionAbsoluteX, y: positionAbsoluteY }, heightWith(s.volumes.length))

  return (
    // Only the card itself is picked up and moved with keys, not whichever of its controls has focus
    <div onFocus={follow} className="nokey relative size-full">
      <article
        className={cn(
          'relative z-10 flex flex-col gap-2 overflow-hidden rounded-xl border bg-card py-3 ps-5 pe-3 text-sm text-card-foreground shadow-sm',
          // Picked up to move, and open in the panel, each marked apart from color alone
          'in-[.selected]:border-dashed in-[.selected]:border-foreground',
          isOpen && 'ring-2 ring-foreground',
          canvas.canMove && 'cursor-grab in-[.dragging]:cursor-grabbing in-[.dragging]:shadow-lg',
        )}
        style={{ height: cardHeight }}
      >
        <LinkAnchors />
        <span aria-hidden="true" className={cn('absolute inset-y-0 start-0 w-1 forced-colors:bg-[CanvasText]', toneBand[state.tone])} />
        <header className="flex min-w-0 items-center gap-2">
          <span className="grid size-7 shrink-0 place-items-center rounded-lg bg-muted">
            <ServiceIcon service={s} className="size-4 text-muted-foreground" />
          </span>
          <Link
            to="/projects/$projectId"
            params={{ projectId: canvas.projectId }}
            search={(prev: ProjectSearch) => ({ ...prev, add: undefined, service: s.id, tab: undefined, release: undefined })}
            data-service-link={s.id}
            aria-current={isOpen ? 'true' : undefined}
            draggable={false}
            className={cn(textLink(), 'min-w-0 truncate font-medium aria-[current]:underline')}
          >
            {s.name}
          </Link>
          <CardMenu service={s} />
        </header>
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
          <StateBadge state={state} oneLine className="gap-2 [&>svg]:mx-1.5" />
          {s.status && s.live && !stopped(s) ? <Replicas ready={s.status.ready} desired={s.status.desired} /> : null}
          <span className="ms-auto flex">
            <StagedMark service={s} />
          </span>
        </div>
        <dl className="mt-auto grid min-w-0 grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-0.5 text-xs">
          {s.domains.length > 0 ? (
            <>
              <dt className="text-muted-foreground">{s.domains.length === 1 ? 'Domain' : 'Domains'}</dt>
              <dd className="flex min-w-0 gap-1">
                <CardDomain domains={s.domains} />
              </dd>
            </>
          ) : null}
          {s.bucket ? (
            <>
              <dt className="text-muted-foreground">Holds</dt>
              <dd className="truncate tabular-nums">{bucketHolds(s, s.bucket)}</dd>
            </>
          ) : (
            <>
              <dt className="text-muted-foreground">Image</dt>
              <dd className="truncate font-mono" title={image}>
                {shortImage(image) || <span className="font-sans text-muted-foreground">None yet</span>}
              </dd>
            </>
          )}
          <dt className="text-muted-foreground">Address</dt>
          <dd className="truncate font-mono">{address ?? <span className="font-sans text-muted-foreground">No ports</span>}</dd>
          {s.uses.length > 0 || s.variablesProblem ? (
            <>
              <dt className="text-muted-foreground">Uses</dt>
              <dd className="flex min-w-0 items-center gap-1">
                <CardUses service={s} services={canvas.services} />
              </dd>
            </>
          ) : null}
          <dt className="text-muted-foreground">Latest</dt>
          <dd className="truncate">{s.latest ? releaseSummary(s.latest) : <span className="text-muted-foreground">No release yet</span>}</dd>
        </dl>
      </article>
      {s.volumes.length > 0 ? <CardVolumes service={s} /> : null}
    </div>
  )
}

// The first domain that works, as a link to it, or else the first, with how it is; then how many more there are
function CardDomain({ domains }: { domains: Domain[] }) {
  const first = domains.find((d) => d.status === 'ready') ?? domains[0]
  const more = domains.length - 1
  const state = domainState(first)
  return (
    <>
      {first.status === 'ready' ? (
        <a
          href={domainUrl(first)}
          target="_blank"
          rel="noreferrer"
          draggable={false}
          title={first.hostname}
          // As the card's menu, a press on it is its own. The underline is close enough not to be cut off with a long name
          className={cn(textLink(true), 'nodrag nopan min-w-0 truncate underline-offset-2')}
        >
          {first.hostname}
          <span className="sr-only"> (opens in a new tab)</span>
        </a>
      ) : (
        <span className="flex min-w-0 items-center gap-1" title={`${first.hostname}: ${state.label}`}>
          <ToneIcon tone={state.tone} />
          <span className="min-w-0 truncate">{first.hostname}</span>
          <span className="sr-only">: {state.label}</span>
        </span>
      )}
      {more > 0 ? (
        <span className="shrink-0 text-muted-foreground">
          <span aria-hidden="true">+{more}</span>
          <span className="sr-only">and {more} more</span>
        </span>
      ) : null}
    </>
  )
}

// The services its variables refer to, which the lines from the card lead to, or that one of them isn't there any more
function CardUses({ service: s, services }: { service: Service; services: Service[] }) {
  if (s.variablesProblem) {
    return (
      <>
        <ToneIcon tone="warning" />
        <span className="min-w-0 truncate" title={s.variablesProblem}>
          Something missing
        </span>
      </>
    )
  }
  const names = services.filter((o) => s.uses.includes(o.id)).map((o) => o.name)
  return (
    <span className="min-w-0 truncate" title={names.join('\n')}>
      {nameList(names)}
    </span>
  )
}

// The service's volumes, hanging below its card, each with what it holds, and a link to its card on the Volumes tab. Of more than fit,
// the last row says how many more there are
function CardVolumes({ service: s }: { service: Service }) {
  const { projectId } = useCanvas()
  const rows = volumeRows(s.volumes.length)
  const shown = s.volumes.length > rows ? s.volumes.slice(0, rows - 1) : s.volumes
  const more = s.volumes.slice(shown.length)
  const row = (key: string, section: string, title: string, name: ReactNode, held?: string) => (
    <li key={key} className="border-b last:border-b-0" style={{ height: volumeRow }}>
      <Link
        to="/projects/$projectId"
        params={{ projectId }}
        search={(prev: ProjectSearch) => ({ ...prev, add: undefined, service: s.id, tab: 'volumes' as const, release: undefined })}
        hash={section}
        draggable={false}
        title={title}
        className={cn(focusRing, 'group flex h-full items-center gap-1.5 rounded-sm px-2.5 focus-visible:ring-inset')}
      >
        <HardDriveIcon aria-hidden="true" className="size-3.5 shrink-0 text-muted-foreground" />
        <span className="min-w-0 truncate group-hover:underline">{name}</span>
        <span className="sr-only">, of {s.name}</span>
        {held ? <span className="ms-auto shrink-0 text-muted-foreground tabular-nums">{held}</span> : null}
      </Link>
    </li>
  )
  return (
    <ul
      aria-label={`${s.name}'s volumes`}
      className="mx-3 overflow-hidden rounded-b-lg border border-t-0 bg-table-header text-xs text-foreground"
      style={{ height: rows * volumeRow }}
    >
      {shown.map((v) => row(v.id, volumeSection(v), `${v.name}, ${whereIs(v)}`, v.name, heldBy(s, v)))}
      {more.length > 0 ? row('more', volumeSection(more[0]), more.map((v) => v.name).join('\n'), plural(more.length, 'more volume', 'more volumes')) : null}
    </ul>
  )
}

// A dot per replica, filled once ready, with the count read out in words
function Replicas({ ready, desired }: { ready: number; desired: number }) {
  return (
    <span className="inline-flex items-center gap-1.5 tabular-nums">
      <span aria-hidden="true" className="flex gap-0.5">
        {Array.from({ length: Math.min(desired, 8) }, (_, i) => (
          <span key={i} className={cn('size-2 rounded-full border border-foreground', i < ready && 'bg-foreground forced-colors:bg-[CanvasText]')} />
        ))}
      </span>
      <span aria-hidden="true">
        {ready}/{desired}
      </span>
      <span className="sr-only">
        {ready} of {desired} replicas ready
      </span>
    </span>
  )
}

// What's done to a card's menu reaches the card too, even from the open menu, which renders outside it: React passes
// events up its own tree. There they'd open the card, pick it up or move it
const stop = (event: SyntheticEvent) => event.stopPropagation()
const contained = { onClick: stop, onKeyDown: stop, onContextMenu: stop }

// The same actions as right-clicking the card, for a keyboard or a touch
function CardMenu({ service }: { service: Service }) {
  const { actionsFor } = useCanvas()
  return (
    <DropdownMenu>
      {/* A press on it is its own: it neither drags the card nor, where that can't move, pans the canvas */}
      <DropdownMenuTrigger onClick={stop} render={<Button variant="ghost" size="icon-sm" className="nodrag nopan ms-auto shrink-0" />}>
        <EllipsisIcon aria-hidden="true" />
        <span className="sr-only">Actions for {service.name}</span>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-max min-w-52" {...contained}>
        <ActionItems groups={actionsFor(service)} />
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
