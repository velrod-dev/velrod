import { Link } from '@tanstack/react-router'
import { PlusIcon } from 'lucide-react'
import type { Project, Service } from '@/api/api.gen'
import { ServiceIcon } from '@/components/service-icon'
import { StateBadge, ToneIcon } from '@/components/state-badge'
import { dayFormat } from '@/lib/format'
import { projectState } from '@/lib/projects'
import { runningCount, serviceState } from '@/lib/services'
import type { Tone } from '@/lib/states'
import { focusRing } from '@/lib/styles'
import { cn } from '@/lib/utils'

// A card's box; its link stretches over it, so hovering the card is hovering the link, and the card shows its focus
const cardClass =
  'relative rounded-lg border bg-card hover:bg-muted/40 has-[a[data-card-link]:focus-visible]:ring-3 has-[a[data-card-link]:focus-visible]:ring-ring'

/**
 * A project at a glance: its name, which opens it, what it's for, its services, and where it runs. Its four rows sit on
 * its grid's rows, through a subgrid, so cards' parts line up across a row. Its heading's level is one below the
 * heading of where it's listed.
 */
export function ProjectCard({
  project: p,
  services,
  heading: Heading,
}: {
  project: Project
  services: Service[]
  heading: 'h2' | 'h3'
}) {
  const state = projectState(p)
  return (
    <article className={cn(cardClass, 'row-span-4 grid grid-rows-subgrid gap-y-2 p-4')}>
      <Heading className="min-w-0 text-[0.9375rem] font-medium wrap-anywhere">
        <Link
          to="/projects/$projectId"
          params={{ projectId: p.id }}
          data-card-link
          className="outline-none after:absolute after:inset-0 after:rounded-lg focus-visible:outline-hidden"
        >
          {p.name}
        </Link>
      </Heading>
      <p className="line-clamp-2 text-sm text-pretty text-muted-foreground">{p.description}</p>
      <CardServices services={services} />
      <footer className="flex min-w-0 flex-col gap-0.5 text-sm text-muted-foreground">
        <span className="min-w-0 wrap-anywhere">
          {p.environment.clusterName} <span aria-hidden="true">·</span>
          <span className="sr-only">, namespace</span> <span className="font-mono text-xs">{p.environment.namespace}</span>
        </span>
        {state ? (
          <StateBadge state={state} />
        ) : (
          <span>
            Created <time dateTime={p.createdAt}>{dayFormat.format(new Date(p.createdAt))}</time>
          </span>
        )}
      </footer>
    </article>
  )
}

// How many tiles a card shows before it counts the rest: two rows of them, at the narrowest card, five wide
const maxTiles = 10

// A segment's color, for a service's tone; the count beside it says what they add up to
const segmentColors: Record<Tone, string> = {
  ok: 'bg-success',
  warning: 'bg-warning',
  bad: 'bg-destructive',
  busy: 'bg-muted-foreground/40',
  idle: 'bg-muted-foreground/20',
}

// The project's services as tiles, each its glyph with its state's mark, over how many run, as a count and a bar
function CardServices({ services }: { services: Service[] }) {
  if (services.length === 0) return <p className="text-sm text-muted-foreground">No services yet</p>
  const shown = services.slice(0, services.length > maxTiles ? maxTiles - 1 : maxTiles)
  const rest = services.length - shown.length
  const states = services.map((s) => serviceState(s))
  const count = runningCount(services)
  return (
    <div className="flex flex-col gap-2">
      <ul aria-label="Services" className="flex flex-wrap gap-1.5">
        {shown.map((s, i) => (
          <li
            key={s.id}
            title={`${s.name}: ${states[i].label}`}
            className="relative flex size-10 items-center justify-center rounded-md border bg-background"
          >
            <ServiceIcon service={s} className="size-4.5 text-muted-foreground" />
            {/* The mark is a shape as well as a color, on the card's own background */}
            <span className="absolute -end-1.5 -bottom-1.5 flex rounded-full bg-card p-px">
              <ToneIcon tone={states[i].tone} />
            </span>
            <span className="sr-only">
              {s.name}, {states[i].label}
            </span>
          </li>
        ))}
        {rest > 0 ? (
          <li className="flex size-10 items-center justify-center rounded-md border text-xs text-muted-foreground tabular-nums">
            +{rest}
            <span className="sr-only"> more</span>
          </li>
        ) : null}
      </ul>
      <div className="flex flex-col gap-1">
        <p className="text-sm text-muted-foreground tabular-nums">{count.text}</p>
        <div aria-hidden="true" className="flex h-1.5 gap-0.5 overflow-hidden rounded-full">
          {states.map((st, i) => (
            <span key={services[i].id} className={cn('flex-1', segmentColors[st.tone])} />
          ))}
        </div>
      </div>
    </div>
  )
}

// The grid's last card, which makes another
export function NewProjectCard() {
  return (
    <Link
      to="/projects/new"
      className={cn(
        focusRing,
        'row-span-4 flex min-h-32 items-center justify-center gap-2 rounded-lg border border-dashed text-sm text-muted-foreground hover:border-foreground/30 hover:bg-muted/40 hover:text-foreground',
      )}
    >
      <PlusIcon aria-hidden="true" className="size-4" />
      New project
    </Link>
  )
}
