import { useQueryClient } from '@tanstack/react-query'
import { Link, useNavigate } from '@tanstack/react-router'
import {
  Background,
  BackgroundVariant,
  Panel,
  ReactFlow,
  ReactFlowProvider,
  useReactFlow,
  type Node,
  type NodeChangeset,
  type NodeProps,
} from '@xyflow/react'
import {
  ArrowDownIcon,
  ArrowLeftIcon,
  ArrowRightIcon,
  ArrowUpIcon,
  EllipsisIcon,
  HardDriveIcon,
  MaximizeIcon,
  MinusIcon,
  PlusIcon,
  type LucideIcon,
} from 'lucide-react'
import { createContext, use, useEffect, useEffectEvent, useRef, useState, type ComponentProps, type FocusEvent, type MouseEvent, type ReactNode, type SyntheticEvent } from 'react'
import {
  getListServicesQueryKey,
  useUpdateProjectLayout,
  type Domain,
  type Project,
  type Service,
  type ServicePlacement,
  type ServicePosition,
  type Volume,
} from '@/api/api.gen'
import { FormErrors } from '@/components/form-field'
import { useServiceActions, type Action } from '@/components/service-actions'
import { ServiceIcon } from '@/components/service-icon'
import { LinkAnchors, UsesLine } from '@/components/service-links'
import { StateBadge, ToneIcon } from '@/components/state-badge'
import { Button } from '@/components/ui/button'
import { ContextMenu, ContextMenuContent, ContextMenuTrigger } from '@/components/ui/context-menu'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { useRefreshServices } from '@/hooks/use-refresh-services'
import { canvasExtent, cardHeight, cardWidth, grid, moved, snap, type Direction } from '@/lib/canvas'
import { plural } from '@/lib/clusters'
import { useColorScheme } from '@/lib/color-scheme'
import { domainState, domainUrl } from '@/lib/domains'
import { formatBytes, nameList } from '@/lib/format'
import { linksOf } from '@/lib/links'
import type { Tone } from '@/lib/states'
import { privateAddress, releaseSummary, runningSettings, serviceState, shortImage, stopped, type ProjectSearch } from '@/lib/services'
import { focusRing, textLink } from '@/lib/styles'
import { cn } from '@/lib/utils'
import { whereIs } from '@/lib/volumes'

type ServiceNode = Node<{ service: Service }, 'service'>

// What every card shares: the project's services, which one is open, whether cards move, and each one's actions
type Canvas = { projectId: string; services: Service[]; open?: string; canMove: boolean; actionsFor: (s: Service) => Action[][] }
const CanvasContext = createContext<Canvas | null>(null)

const nodeTypes = { service: ServiceCard }
const linkTypes = { uses: UsesLine }

// Positions reach the server this long after the last move, so a run of arrow keys saves once
const saveAfter = 400
const fitOptions = { maxZoom: 1, padding: 0.2 }

// How the canvas opens: with every card in view, or on a phone, where they'd be too small to read, with the first of
// them at a size that reads and the edge of the next beside it
function openingFit(nodes: ServiceNode[]) {
  const first = nodes.toSorted((a, b) => a.position.y - b.position.y || a.position.x - b.position.x).at(0)
  if (!first || !window.matchMedia('(width < 40rem)').matches) return fitOptions
  return { nodes: [{ id: first.id }], minZoom: 0.85, maxZoom: 0.85 }
}

const asNode = (s: Service, position: ServicePosition, prev?: ServiceNode): ServiceNode => ({
  ...prev,
  id: s.id,
  type: 'service',
  position,
  data: { service: s },
  width: cardWidth,
  height: cardHeight,
  ariaLabel: s.name,
  className: cn('rounded-xl', focusRing),
})

// The services as cards, each where it was saved, or where it was moved to while that's on its way
function merged(prev: ServiceNode[], services: Service[], unsaved: Record<string, ServicePosition>) {
  const byId = new Map(prev.map((n) => [n.id, n]))
  return services.map((s) => {
    const node = byId.get(s.id)
    const position = unsaved[s.id] ?? (node?.dragging ? node.position : s.position)
    return asNode(s, position, node)
  })
}

const placement = (n: Pick<ServiceNode, 'id' | 'position'>): ServicePlacement => ({
  serviceId: n.id,
  position: { x: snap(n.position.x), y: snap(n.position.y) },
})

const moves: { d: Direction; label: string; icon: LucideIcon }[] = [
  { d: 'left', label: 'Move left', icon: ArrowLeftIcon },
  { d: 'right', label: 'Move right', icon: ArrowRightIcon },
  { d: 'up', label: 'Move up', icon: ArrowUpIcon },
  { d: 'down', label: 'Move down', icon: ArrowDownIcon },
]

type CanvasProps = {
  project: Project
  services: Service[]
  open?: string
  canDeploy: boolean
  onNotice: (message: string) => void
  // What floats over the top of the canvas, such as staged changes and notices
  children?: ReactNode
}

/**
 * The project's home: its services as cards on a canvas that pans and zooms, filling the space. Right-click the canvas
 * to add a service, or a card for what its service can do, which its ⋯ button also opens for a
 * keyboard. People who may deploy drag cards, which snap to the grid, or move them with the arrow keys once picked with
 * Enter; positions save for everyone. A card's name opens it in the panel beside the canvas.
 */
export function ServiceCanvas(props: CanvasProps) {
  return (
    // Around the menus too, which render outside the flow but fit and zoom it
    <ReactFlowProvider>
      {/* Each project's own, so one's moves are never saved as another's */}
      <CanvasBody key={props.project.id} {...props} />
    </ReactFlowProvider>
  )
}

function CanvasBody({ project, services, open, canDeploy, onNotice, children }: CanvasProps) {
  const projectId = project.id
  const canMove = canDeploy && !project.deleting
  const queryClient = useQueryClient()
  const refresh = useRefreshServices(projectId)
  const navigate = useNavigate()
  const flow = useReactFlow()
  const scheme = useColorScheme()
  const [nodes, setNodes] = useState<ServiceNode[]>(() => merged([], services, {}))
  const [opening] = useState(() => openingFit(nodes))
  // Positions sent or about to be, kept over what the server last said until it says them back
  const [unsaved, setUnsaved] = useState<Record<string, ServicePosition>>({})
  const [seen, setSeen] = useState(services)
  const [announcement, setAnnouncement] = useState('')
  const [failed, setFailed] = useState('')
  // What the context menu is for: a card's service, or the canvas when none
  const [target, setTarget] = useState<string>()
  const queued = useRef(new Map<string, ServicePlacement>())
  const timer = useRef<number>(undefined)
  const actions = useServiceActions(project, canDeploy, onNotice)

  // On the mutation itself, so each save is seen to: one still going as the canvas closes, and one another followed
  const save = useUpdateProjectLayout({
    mutation: {
      onSuccess: () => refresh(),
      onError: (error, { data }) => {
        // Back to where the server has them, since that's where everyone else sees them, but for those moved again since
        const sent = new Map(data.items.map((i) => [i.serviceId, i.position]))
        const still = (id: string, at: ServicePosition) => sent.get(id)?.x === at.x && sent.get(id)?.y === at.y
        const saved = new Map(
          queryClient.getQueryData<Service[]>(getListServicesQueryKey(projectId))?.map((s) => [s.id, s.position]),
        )
        setUnsaved((prev) => Object.fromEntries(Object.entries(prev).filter(([id, at]) => !still(id, at))))
        setNodes((prev) => prev.map((n) => (still(n.id, n.position) ? { ...n, position: saved.get(n.id) ?? n.position } : n)))
        setFailed(error.message)
      },
    },
  })

  // New word from the server: take its services, keeping what's moved here and not saved yet
  if (services !== seen) {
    setSeen(services)
    const pending = Object.fromEntries(
      Object.entries(unsaved).filter(([id, p]) => {
        const s = services.find((x) => x.id === id)
        return s && (s.position.x !== p.x || s.position.y !== p.y)
      }),
    )
    setUnsaved(pending)
    setNodes((prev) => merged(prev, services, pending))
  }

  const flush = () => {
    window.clearTimeout(timer.current)
    const items = [...queued.current.values()]
    queued.current.clear()
    if (items.length === 0) return
    save.mutate({ projectId, data: { items } })
  }

  // Leaving the canvas saves what still waits
  const flushLast = useEffectEvent(flush)
  useEffect(() => () => flushLast(), [])

  const queue = (items: ServicePlacement[]) => {
    setFailed('')
    for (const item of items) queued.current.set(item.serviceId, item)
    setUnsaved((prev) => ({ ...prev, ...Object.fromEntries(items.map((i) => [i.serviceId, i.position])) }))
    window.clearTimeout(timer.current)
    timer.current = window.setTimeout(flush, saveAfter)
  }

  const place = (to: ServicePlacement[]) => {
    const known = to.filter((p) => nodes.some((n) => n.id === p.serviceId))
    const byId = new Map(known.map((p) => [p.serviceId, p.position]))
    setNodes((prev) => prev.map((n) => ({ ...n, position: byId.get(n.id) ?? n.position })))
    queue(known)
  }

  const onNodesChange = (changes: NodeChangeset<ServiceNode>) => {
    setNodes((prev) => changes.applyTo(prev))
    // A drag's end, or an arrow key's step, which has no dragging flag; not each step of a drag
    const settled = changes.getByType('position').filter((c) => c.position && c.dragging !== true)
    if (settled.length > 0) queue(settled.map((c) => placement({ id: c.id, position: c.position! })))
  }

  const move = (s: Service, d: Direction) => {
    const node = nodes.find((n) => n.id === s.id)
    if (!node) return
    place([placement({ id: s.id, position: moved(node.position, d) })])
    setAnnouncement(`Moved ${s.name} ${d}.`)
  }

  const actionsFor = (s: Service): Action[][] => [
    ...actions.of(s),
    canMove && !s.deleting ? moves.map(({ d, label, icon }) => ({ label, icon, run: () => move(s, d), keepOpen: true })) : [],
    ...actions.removal(s),
  ]

  const add = () =>
    void navigate({
      to: '/projects/$projectId',
      params: { projectId },
      search: (prev: ProjectSearch) => ({ ...prev, service: undefined, tab: undefined, release: undefined, add: 'image' as const }),
    })
  const canAdd = canDeploy && !project.deleting

  const canvasActions: Action[][] = [
    canAdd ? [{ label: 'Add a service from an image', icon: PlusIcon, run: add }] : [],
    [{ label: 'Fit every card in view', icon: MaximizeIcon, run: () => void flow.fitView(fitOptions) }],
  ]

  const onNodeClick = (event: MouseEvent, node: ServiceNode) => {
    // The card's own controls do what they say; anywhere else on it opens it
    if ((event.target as Element).closest('a, button')) return
    void navigate({
      to: '/projects/$projectId',
      params: { projectId },
      search: (prev: ProjectSearch) => ({ ...prev, add: undefined, service: node.id, tab: undefined, release: undefined }),
    })
  }

  const targetService = services.find((s) => s.id === target)
  const links = linksOf(
    nodes.map((n) => ({ id: n.id, position: n.position, uses: n.data.service.uses })),
    open,
  )

  return (
    <CanvasContext value={{ projectId, services, open, canMove, actionsFor }}>
      {/* Focusable from script: what moves focus after deploying changes or deleting a service lands here */}
      <section
        id="services-heading"
        tabIndex={-1}
        aria-label={`${project.name}'s canvas`}
        className="relative flex min-h-0 flex-1 flex-col outline-none"
      >
        <ContextMenu>
          <ContextMenuTrigger
            className="flex min-h-0 flex-1 flex-col"
            onContextMenuCapture={(e) => setTarget((e.target as Element).closest('.react-flow__node')?.getAttribute('data-id') ?? undefined)}
          >
            <ReactFlow<ServiceNode>
              nodes={nodes}
              nodeTypes={nodeTypes}
              edges={links}
              edgeTypes={linkTypes}
              onNodesChange={onNodesChange}
              onNodeClick={onNodeClick}
              forceColorMode={scheme}
              fitView
              fitViewOptions={opening}
              minZoom={0.25}
              maxZoom={1.5}
              snapToGrid
              snapGrid={[grid, grid]}
              nodeExtent={canvasExtent}
              nodesDraggable={canMove}
              nodesFocusable={canMove}
              elementsSelectable={canMove}
              nodesConnectable={false}
              deleteKeyCode={null}
              panOnScroll
              zoomOnDoubleClick={false}
              ariaLabelConfig={{
                'node.a11yDescription.default':
                  'Press Enter to pick up this card, then arrow keys to move it, with Shift to move it further. Escape puts it down.',
                'node.a11yDescription.ariaLiveMessage': ({ direction }) => `Moved ${direction}.`,
              }}
            >
              <Background variant={BackgroundVariant.Lines} gap={grid * 4} color="var(--border)" />
              <Panel position="top-center" className="flex max-w-[calc(100%-2rem)] flex-col items-center gap-2">
                {children}
              </Panel>
              <Panel position="bottom-center" className="max-w-[calc(100%-2rem)]">
                <div
                  role="toolbar"
                  aria-label="Canvas"
                  className="flex flex-wrap items-center justify-center gap-1 rounded-xl border bg-background p-1 shadow-lg forced-colors:border-[CanvasText]"
                >
                  {canAdd ? (
                    <Button size="sm" onClick={add}>
                      <PlusIcon aria-hidden="true" />
                      Add service
                    </Button>
                  ) : null}
                  {canAdd ? <Divider /> : null}
                  <IconButton label="Zoom out" icon={MinusIcon} onClick={() => void flow.zoomOut()} />
                  <IconButton label="Zoom in" icon={PlusIcon} onClick={() => void flow.zoomIn()} />
                  <IconButton label="Fit every card in view" icon={MaximizeIcon} onClick={() => void flow.fitView(fitOptions)} />
                </div>
              </Panel>
            </ReactFlow>
          </ContextMenuTrigger>
          <ContextMenuContent className="min-w-52">
            {targetService ? (
              // Named by the service it's for, which a label does only inside a group
              <DropdownMenuGroup>
                <DropdownMenuLabel>{targetService.name}</DropdownMenuLabel>
                <MenuItems groups={actionsFor(targetService)} />
              </DropdownMenuGroup>
            ) : (
              <MenuItems groups={canvasActions} />
            )}
          </ContextMenuContent>
        </ContextMenu>
        {services.length === 0 ? <NoServices project={project} onAdd={canAdd ? add : undefined} /> : null}
        {/* Present from the start, so what it says later is announced */}
        <Announcer message={announcement} />
        {failed ? (
          <div className="absolute inset-x-4 bottom-20 mx-auto max-w-md rounded-lg bg-background shadow-md">
            <FormErrors title="Couldn't save where the cards are" errors={[failed]} />
          </div>
        ) : null}
      </section>
      {actions.dialogs}
    </CanvasContext>
  )
}

const Divider = () => <span aria-hidden="true" className="mx-0.5 h-5 w-px bg-border" />

function IconButton({ label, icon: Icon, ...props }: { label: string; icon: LucideIcon } & ComponentProps<typeof Button>) {
  return (
    <Button variant="ghost" size="icon-sm" {...props}>
      <Icon aria-hidden="true" />
      <span className="sr-only">{label}</span>
    </Button>
  )
}

// A menu's groups of actions, between separators; Move stays open, so a card can move several steps
function MenuItems({ groups }: { groups: Action[][] }) {
  return groups
    .filter((g) => g.length > 0)
    .flatMap((group, i) => [
      ...(i > 0 ? [<DropdownMenuSeparator key={`separator-${i}`} />] : []),
      ...group.map(({ label, icon: Icon, run, destructive, keepOpen }) => (
        <DropdownMenuItem key={label} variant={destructive ? 'destructive' : 'default'} closeOnClick={!keepOpen} onClick={run}>
          <Icon aria-hidden="true" />
          {label}
        </DropdownMenuItem>
      )),
    ])
}

// No services yet: what they are, and how to add one, over the empty canvas
function NoServices({ project, onAdd }: { project: Project; onAdd?: () => void }) {
  return (
    <div className="pointer-events-none absolute inset-0 grid place-items-center p-4">
      <div className="pointer-events-auto flex max-w-sm flex-col items-center gap-3 rounded-xl border bg-background p-6 text-center shadow-sm">
        <h2 className="text-sm font-medium">No services yet</h2>
        <p className="text-sm text-pretty text-muted-foreground">
          A service runs an image, such as nginx or your own app's, in {project.name}'s namespace on{' '}
          {project.environment.clusterName}, where the project's other services reach it by name.
        </p>
        {onAdd ? (
          <>
            <Button onClick={onAdd}>
              <PlusIcon aria-hidden="true" />
              Add service
            </Button>
            <p className="text-xs text-muted-foreground">Or right-click the canvas.</p>
          </>
        ) : null}
      </div>
    </div>
  )
}

// A polite live region that's empty until it has something to say
function Announcer({ message }: { message: string }) {
  const ref = useRef<HTMLParagraphElement>(null)
  useEffect(() => {
    if (ref.current) ref.current.textContent = message
  }, [message])
  return <p ref={ref} role="status" className="sr-only" />
}

// Keeps a card in view as focus reaches something on it. Where it is comes from the flow, not the page: the browser
// scrolls what gets focus into view itself, which the flow then undoes
function useFollowFocus(position: ServicePosition) {
  const { setCenter, getViewport } = useReactFlow()
  return (event: FocusEvent<HTMLElement>) => {
    const pane = event.currentTarget.closest('.react-flow')
    if (!pane) return
    const { x, y, zoom } = getViewport()
    const left = position.x * zoom + x
    const top = position.y * zoom + y
    const inView = left >= 0 && top >= 0 && left + cardWidth * zoom <= pane.clientWidth && top + cardHeight * zoom <= pane.clientHeight
    if (!inView) void setCenter(position.x + cardWidth / 2, position.y + cardHeight / 2, { zoom })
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

// A service's card: its tone down its side, its icon, name and menu, then how it runs
function ServiceCard({ data, positionAbsoluteX, positionAbsoluteY }: NodeProps<ServiceNode>) {
  const canvas = use(CanvasContext)!
  const s = data.service
  const state = serviceState(s)
  const address = privateAddress(s)
  const { image } = runningSettings(s)
  const isOpen = canvas.open === s.id
  const follow = useFollowFocus({ x: positionAbsoluteX, y: positionAbsoluteY })

  return (
    <article
      onFocus={follow}
      className={cn(
        // Only the card itself is picked up and moved with keys, not whichever of its controls has focus
        'nokey',
        'relative flex size-full flex-col gap-2 overflow-hidden rounded-xl border bg-card py-3 ps-5 pe-3 text-sm text-card-foreground shadow-sm',
        // Picked up to move, and open in the panel, each marked apart from color alone
        'in-[.selected]:border-dashed in-[.selected]:border-foreground',
        isOpen && 'ring-2 ring-foreground',
        canvas.canMove && 'cursor-grab in-[.dragging]:cursor-grabbing in-[.dragging]:shadow-lg',
      )}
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
        <StateBadge state={state} oneLine />
        {s.status && s.live && !stopped(s) ? <Replicas ready={s.status.ready} desired={s.status.desired} /> : null}
        {s.volumes.length > 0 ? <CardVolumes volumes={s.volumes} /> : null}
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
        <dt className="text-muted-foreground">Image</dt>
        <dd className="truncate font-mono" title={image}>
          {shortImage(image)}
        </dd>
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

// That the service keeps data, with how much once it's read
function CardVolumes({ volumes }: { volumes: Volume[] }) {
  const used = volumes.reduce((sum, v) => sum + (v.usedBytes ?? 0), 0)
  return (
    <span className="inline-flex items-center gap-1 tabular-nums" title={volumes.map((v) => `${v.name}, ${whereIs(v)}`).join('\n')}>
      <HardDriveIcon aria-hidden="true" className="size-3.5 text-muted-foreground" />
      {used > 0 ? (
        <span>
          {formatBytes(used)}
          <span className="sr-only"> in {plural(volumes.length, 'volume', 'volumes')}</span>
        </span>
      ) : (
        plural(volumes.length, 'volume', 'volumes')
      )}
    </span>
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
  const { actionsFor } = use(CanvasContext)!
  return (
    <DropdownMenu>
      {/* A press on it is its own: it neither drags the card nor, where that can't move, pans the canvas */}
      <DropdownMenuTrigger onClick={stop} render={<Button variant="ghost" size="icon-sm" className="nodrag nopan ms-auto shrink-0" />}>
        <EllipsisIcon aria-hidden="true" />
        <span className="sr-only">Actions for {service.name}</span>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-max min-w-52" {...contained}>
        <MenuItems groups={actionsFor(service)} />
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
