import { useQueryClient } from '@tanstack/react-query'
import { useNavigate } from '@tanstack/react-router'
import {
  Background,
  BackgroundVariant,
  Panel,
  ReactFlow,
  ReactFlowProvider,
  useReactFlow,
  useViewportStore,
  type NodeChangeset,
} from '@xyflow/react'
import {
  ArchiveIcon,
  BoxIcon,
  ContainerIcon,
  DatabaseIcon,
  FolderGit2Icon,
  LayoutTemplateIcon,
  MaximizeIcon,
  MinusIcon,
  PlusIcon,
  type LucideIcon,
} from 'lucide-react'
import { useEffect, useEffectEvent, useMemo, useRef, useState, type ComponentProps, type MouseEvent, type ReactNode } from 'react'
import {
  getListServicesQueryKey,
  useUpdateProjectLayout,
  type Project,
  type Service,
  type ServicePlacement,
  type ServicePosition,
  type TemplateCategory,
} from '@/api/api.gen'
import { ActionItems } from '@/components/action-items'
import { AddTemplate } from '@/components/add-template'
import { FormErrors } from '@/components/form-field'
import { useServiceActions, type Action } from '@/components/service-actions'
import { ServiceCard } from '@/components/service-card'
import { UsesLine } from '@/components/service-links'
import { Button } from '@/components/ui/button'
import { ContextMenu, ContextMenuContent, ContextMenuTrigger } from '@/components/ui/context-menu'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { useAsking } from '@/hooks/use-asking'
import { CanvasContext } from '@/hooks/use-canvas'
import { useRefreshServices } from '@/hooks/use-refresh-services'
import { useStaged } from '@/hooks/use-staged'
import { canvasExtent, cardWidth, grid, heightWith, snap, type CardNode } from '@/lib/canvas'
import { useColorScheme } from '@/lib/color-scheme'
import { linksOf, movedLinks, type Card } from '@/lib/links'
import type { NewServiceFrom, ProjectSearch } from '@/lib/services'
import { focusRing } from '@/lib/styles'
import { cn } from '@/lib/utils'

const nodeTypes = { service: ServiceCard }
const linkTypes = { uses: UsesLine }

// Positions reach the server this long after the last move, so a run of arrow keys saves once
const saveAfter = 400
// Clear of what floats over the canvas: the changes to deploy above, and its tools below
const fitOptions = { maxZoom: 1, padding: { top: '136px', bottom: '88px', x: '32px' } } as const

// How the canvas opens: with every card in view, or on a phone, where they'd be too small to read, with the first of
// them at a size that reads and the edge of the next beside it
function openingFit(nodes: CardNode[]) {
  const first = nodes.toSorted((a, b) => a.position.y - b.position.y || a.position.x - b.position.x).at(0)
  if (!first || !window.matchMedia('(width < 40rem)').matches) return fitOptions
  return { nodes: [{ id: first.id }], minZoom: 0.85, maxZoom: 0.85 }
}

const asNode = (s: Service, position: ServicePosition, prev?: CardNode): CardNode => ({
  ...prev,
  id: s.id,
  type: 'service',
  position,
  data: { service: s },
  width: cardWidth,
  height: heightWith(s.volumes.length),
  ariaLabel: s.name,
  className: cn('rounded-xl', focusRing),
})

// The services as cards, each where it was saved, or where it was moved to while that's on its way
function merged(prev: CardNode[], services: Service[], unsaved: Record<string, ServicePosition>) {
  const byId = new Map(prev.map((n) => [n.id, n]))
  return services.map((s) => {
    const node = byId.get(s.id)
    const position = unsaved[s.id] ?? (node?.dragging ? node.position : s.position)
    return asNode(s, position, node)
  })
}

// A service's card as lines see it
const cardOf = (s: Service, position: ServicePosition): Card => ({ id: s.id, box: { ...position, height: heightWith(s.volumes.length) }, uses: s.uses })

const placement = (n: Pick<CardNode, 'id' | 'position'>): ServicePlacement => ({
  serviceId: n.id,
  position: { x: snap(n.position.x), y: snap(n.position.y) },
})

type CanvasProps = {
  project: Project
  services: Service[]
  open?: string
  // One just added here, to bring into view
  added?: string
  canDeploy: boolean
  onNotice: (message: string) => void
  // Once one is added from a template here, which adding another service does in the panel
  onAdded: (service: Service) => void
  // What floats over the top of the canvas, such as staged changes and notices
  children?: ReactNode
}

/**
 * The project's home: its services as cards on a canvas that pans and zooms, filling the space, each with its volumes hanging
 * below it. Right-click the canvas to add to the project, as Add does, or a card for what its service can do, which its ⋯
 * button also opens for a keyboard. People who may deploy drag cards, which snap to the grid, or move them with the arrow keys once picked with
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

function CanvasBody({ project, services, open, added, canDeploy, onNotice, onAdded, children }: CanvasProps) {
  const projectId = project.id
  const canMove = canDeploy && !project.deleting
  const queryClient = useQueryClient()
  const refresh = useRefreshServices(projectId)
  const navigate = useNavigate()
  const flow = useReactFlow()
  const scheme = useColorScheme()
  const [nodes, setNodes] = useState<CardNode[]>(() => merged([], services, {}))
  const [opening] = useState(() => openingFit(nodes))
  // Positions sent or about to be, kept over what the server last said until it says them back
  const [unsaved, setUnsaved] = useState<Record<string, ServicePosition>>({})
  const [seen, setSeen] = useState(services)
  const [failed, setFailed] = useState('')
  // What the context menu is for: a card's service, or the canvas when none
  const [target, setTarget] = useState<string>()
  const queued = useRef(new Map<string, ServicePlacement>())
  const timer = useRef<number>(undefined)
  const actions = useServiceActions(project, canDeploy, onNotice)
  // While something waits to be deployed, or there's nothing yet, that's what the canvas has to do first, and Add stands back
  const { services: staged } = useStaged()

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

  const onNodesChange = (changes: NodeChangeset<CardNode>) => {
    setNodes((prev) => changes.applyTo(prev))
    // A drag's end, or an arrow key's step, which has no dragging flag; not each step of a drag
    const settled = changes.getByType('position').filter((c) => c.position && c.dragging !== true)
    if (settled.length > 0) queue(settled.map((c) => placement({ id: c.id, position: c.position! })))
  }

  const add = (from: NewServiceFrom) => () =>
    void navigate({
      to: '/projects/$projectId',
      params: { projectId },
      search: (prev: ProjectSearch) => ({ ...prev, service: undefined, tab: undefined, release: undefined, add: from }),
    })
  const { ref: templateDialog, asked: category = 'databases', ask: askTemplate } = useAsking<TemplateCategory>()
  const toCome = { run: () => {}, unavailable: 'Not yet available' }
  // What a project can have, by where it comes from, those still to come among them
  const additions: Action[] =
    canDeploy && !project.deleting
      ? [
          { label: 'Image', icon: ContainerIcon, run: add('image') },
          { label: 'Empty service', icon: BoxIcon, run: add('empty') },
          { label: 'Database', icon: DatabaseIcon, run: () => askTemplate('databases') },
          { label: 'Bucket', icon: ArchiveIcon, run: () => askTemplate('buckets') },
          { label: 'GitHub repository', icon: FolderGit2Icon, ...toCome },
          { label: 'Template', icon: LayoutTemplateIcon, ...toCome },
        ]
      : []
  const view: Action[] = [{ label: 'Fit every card in view', icon: MaximizeIcon, run: () => void flow.fitView(fitOptions) }]

  // The open service's card comes to the middle of what the panel leaves of the canvas, at a size that reads, as it opens and
  // as that room changes
  const width = useViewportStore((s) => s.width)
  const placed = nodes.some((n) => n.id === open)
  useEffect(() => {
    if (!open || !placed || !width) return
    const zoom = Math.min(1, Math.max(flow.getZoom(), 0.75))
    const smooth = window.matchMedia('(prefers-reduced-motion: no-preference)').matches
    void flow.fitView({ ...fitOptions, nodes: [{ id: open }], minZoom: zoom, maxZoom: zoom, duration: smooth ? 250 : 0 })
  }, [open, placed, width, flow])

  // A card that lands out of sight comes into view with the rest, once the panel it was added in has made room
  const landed = nodes.some((n) => n.id === added)
  useEffect(() => {
    if (!landed) return
    const timer = window.setTimeout(() => void flow.fitView(fitOptions), 100)
    return () => window.clearTimeout(timer)
  }, [added, landed, flow])

  const onNodeClick = (event: MouseEvent, node: CardNode) => {
    // The card's own controls do what they say; anywhere else on it opens it
    if ((event.target as Element).closest('a, button')) return
    void navigate({
      to: '/projects/$projectId',
      params: { projectId },
      search: (prev: ProjectSearch) => ({ ...prev, add: undefined, service: node.id, tab: undefined, release: undefined }),
    })
  }

  const targetService = services.find((s) => s.id === target)
  // Where the cards were last put, and so every line between them, stays the same while one is dragged, which only moves its own
  const settled = useMemo(() => linksOf(services.map((s) => cardOf(s, unsaved[s.id] ?? s.position)), open), [services, unsaved, open])
  const links = movedLinks(settled, nodes.map((n) => cardOf(n.data.service, n.position)), new Set(nodes.filter((n) => n.dragging).map((n) => n.id)), open)

  return (
    <CanvasContext value={{ projectId, services, open, canMove, actionsFor: actions.of }}>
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
            <ReactFlow<CardNode>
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
              {/* As wide as the canvas, for what's in it to fill, and out of the mouse's way around that */}
              <Panel position="top-center" className="pointer-events-none flex w-[calc(100%-2rem)] flex-col items-center gap-2 *:pointer-events-auto">
                {children}
              </Panel>
              <Panel position="bottom-center" className="w-max max-w-[calc(100%-2rem)]">
                <div
                  role="toolbar"
                  aria-label="Canvas"
                  className="flex flex-wrap items-center justify-center gap-1 rounded-xl border bg-background p-1 shadow-lg forced-colors:border-[CanvasText]"
                >
                  {additions.length > 0 ? (
                    <>
                      <AddMenu additions={additions} size="sm" side="top" variant={staged.length > 0 || services.length === 0 ? 'outline' : 'default'} />
                      <Divider />
                    </>
                  ) : null}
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
                <ActionItems groups={actions.of(targetService)} />
              </DropdownMenuGroup>
            ) : (
              <>
                {additions.length > 0 ? (
                  <DropdownMenuGroup>
                    <DropdownMenuLabel>Add to {project.name}</DropdownMenuLabel>
                    <ActionItems groups={[additions]} />
                  </DropdownMenuGroup>
                ) : null}
                {additions.length > 0 ? <DropdownMenuSeparator /> : null}
                <ActionItems groups={[view]} />
              </>
            )}
          </ContextMenuContent>
        </ContextMenu>
        {services.length === 0 ? <NoServices project={project} additions={additions} /> : null}
        {failed ? (
          <div className="absolute inset-x-4 bottom-20 mx-auto max-w-md rounded-lg bg-background shadow-md">
            <FormErrors title="Couldn't save where the cards are" errors={[failed]} />
          </div>
        ) : null}
      </section>
      {actions.dialogs}
      {additions.length > 0 ? <AddTemplate key={category} ref={templateDialog} category={category} project={project} services={services} onAdded={onAdded} /> : null}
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

/** What a project can have, from a button, as right-clicking the canvas lists it. */
function AddMenu({ additions, size, side, variant }: { additions: Action[]; size?: 'sm'; side?: 'top'; variant?: 'default' | 'outline' }) {
  return (
    <DropdownMenu>
      <DropdownMenuTrigger render={<Button size={size} variant={variant} />}>
        <PlusIcon aria-hidden="true" />
        Add
      </DropdownMenuTrigger>
      <DropdownMenuContent side={side} className="w-max min-w-52">
        <ActionItems groups={[additions]} />
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

// No services yet: what they are, and how to add one, over the empty canvas
function NoServices({ project, additions }: { project: Project; additions: Action[] }) {
  return (
    <div className="pointer-events-none absolute inset-0 grid place-items-center p-4">
      <div className="pointer-events-auto flex max-w-sm flex-col items-center gap-3 rounded-xl border bg-background p-6 text-center shadow-sm">
        <h2 className="text-sm font-medium">No services yet</h2>
        <p className="text-sm text-pretty text-muted-foreground">
          A service runs a database, a bucket for files, or an image such as your own app's, in {project.name}'s namespace on{' '}
          {project.environment.clusterName}, where the project's other services reach it by name.
          {additions.length > 0 ? ' Add as many as you need, then deploy them together.' : ''}
        </p>
        {additions.length > 0 ? (
          <>
            <AddMenu additions={additions} />
            <p className="text-xs text-muted-foreground">Or right-click the canvas.</p>
          </>
        ) : null}
      </div>
    </div>
  )
}
