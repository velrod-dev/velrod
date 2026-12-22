import { Link } from '@tanstack/react-router'
import { ChevronLeftIcon, ChevronRightIcon } from 'lucide-react'
import { useCallback, useEffect, useRef, useState } from 'react'
import type { Project, Service } from '@/api/api.gen'
import { ProjectCard } from '@/components/project-card'
import { Button } from '@/components/ui/button'
import { recentProjects } from '@/lib/projects'
import { servicesByProject } from '@/lib/services'
import { textLink } from '@/lib/styles'
import { cn } from '@/lib/utils'

type Edges = { overflows: boolean; atStart: boolean; atEnd: boolean }

// Where the row is scrolled to, from its own scroll position, so the buttons always match what's shown
function edgesOf(row: HTMLElement): Edges {
  // Scrolling runs the other way in a right-to-left page
  const scrolled = Math.abs(row.scrollLeft)
  const room = row.scrollWidth - row.clientWidth
  return { overflows: room > 1, atStart: scrolled < 1, atEnd: scrolled > room - 1 }
}

/**
 * The projects you opened lately, latest first, in one row that scrolls sideways and snaps to each card. Previous and
 * Next scroll it a card at a time, and show only while it's wider than the page; Tab moves through the cards as well.
 */
export function RecentProjects({ projects, services }: { projects: Project[]; services: Service[] }) {
  const recent = recentProjects(projects)
  const byProject = servicesByProject(services)
  const rowRef = useRef<HTMLUListElement>(null)
  const [edges, setEdges] = useState<Edges>({ overflows: false, atStart: true, atEnd: true })
  const update = useCallback(() => {
    if (rowRef.current) setEdges(edgesOf(rowRef.current))
  }, [])

  useEffect(() => {
    const row = rowRef.current
    if (!row) return
    update()
    const resized = new ResizeObserver(update)
    resized.observe(row)
    // Settled scrolls, where supported, else each scroll
    const event = 'onscrollend' in window ? 'scrollend' : 'scroll'
    row.addEventListener(event, update, { passive: true })
    return () => {
      resized.disconnect()
      row.removeEventListener(event, update)
    }
  }, [update, recent.length])

  // One card along, from where the row is: the next card's start is a card's width and a gap away
  const scrollByCard = (direction: 1 | -1) => {
    const row = rowRef.current
    const card = row?.firstElementChild
    if (!row || !(card instanceof HTMLElement)) return
    const gap = parseFloat(getComputedStyle(row).columnGap) || 0
    const rtl = getComputedStyle(row).direction === 'rtl' ? -1 : 1
    const smooth = matchMedia('(prefers-reduced-motion: no-preference)').matches
    row.scrollBy({ left: direction * rtl * (card.offsetWidth + gap), behavior: smooth ? 'smooth' : 'auto' })
  }

  return (
    <section aria-labelledby="recent-projects-heading" className="flex min-w-0 flex-col gap-3">
      <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1">
        <h2 id="recent-projects-heading" className="text-[0.9375rem] font-medium">
          Recent projects
        </h2>
        <div className="flex items-center gap-1">
          <Link to="/projects" className={cn(textLink(), 'me-2 text-sm')}>
            All projects
          </Link>
          {edges.overflows ? (
            <>
              {/* Not disabled at an end, which would drop focus: a press there does nothing */}
              <Button
                type="button"
                variant="outline"
                size="icon-sm"
                aria-disabled={edges.atStart}
                onClick={() => !edges.atStart && scrollByCard(-1)}
                className="aria-disabled:opacity-50 pointer-coarse:size-10"
              >
                <ChevronLeftIcon aria-hidden="true" className="rtl:rotate-180" />
                <span className="sr-only">Show previous projects</span>
              </Button>
              <Button
                type="button"
                variant="outline"
                size="icon-sm"
                aria-disabled={edges.atEnd}
                onClick={() => !edges.atEnd && scrollByCard(1)}
                className="aria-disabled:opacity-50 pointer-coarse:size-10"
              >
                <ChevronRightIcon aria-hidden="true" className="rtl:rotate-180" />
                <span className="sr-only">Show next projects</span>
              </Button>
            </>
          ) : null}
        </div>
      </div>
      {/* Columns of cards that each span its four rows, so their parts line up along the row as on the Projects page. Its
          padding keeps a focused card's ring clear of the edges it scrolls within, and none stops under a fade. */}
      <ul
        ref={rowRef}
        className="scroll-fade-x -m-1 grid snap-x snap-mandatory auto-cols-[min(18rem,85%)] grid-flow-col grid-rows-[repeat(4,auto)] gap-x-4 scroll-px-10 overflow-x-auto overscroll-x-contain px-1 pt-1 pb-3 motion-safe:scroll-smooth"
      >
        {recent.map((p) => (
          <li key={p.id} className="row-span-4 grid snap-start grid-rows-subgrid">
            <ProjectCard project={p} services={byProject.get(p.id) ?? []} heading="h3" />
          </li>
        ))}
      </ul>
    </section>
  )
}
