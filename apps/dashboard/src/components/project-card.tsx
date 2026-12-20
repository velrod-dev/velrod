import { Link } from '@tanstack/react-router'
import { PlusIcon } from 'lucide-react'
import type { Project } from '@/api/api.gen'
import { StateBadge } from '@/components/state-badge'
import { dayFormat } from '@/lib/format'
import { projectState } from '@/lib/projects'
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
export function ProjectCard({ project: p, heading: Heading }: { project: Project; heading: 'h2' | 'h3' }) {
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
      <p className="text-sm text-muted-foreground">No services yet</p>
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
