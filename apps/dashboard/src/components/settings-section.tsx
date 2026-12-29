import type { MouseEvent, ReactNode } from 'react'
import { focusRing } from '@/lib/styles'
import { cn } from '@/lib/utils'

export type Section = { id: string; title: string }

// Scrolls to a section and moves focus to its heading, which a link within the page would do but for adding to its URL
function goTo(event: MouseEvent<HTMLAnchorElement>, id: string) {
  const heading = document.getElementById(`${id}-heading`)
  if (!heading) return
  event.preventDefault()
  heading.focus({ preventScroll: true })
  const smooth = matchMedia('(prefers-reduced-motion: no-preference)').matches
  document.getElementById(id)?.scrollIntoView({ block: 'start', behavior: smooth ? 'smooth' : 'auto' })
}

/** Settings in sections, one after another, with links to each beside them where there's room, which stay as they scroll. */
export function SettingsLayout({ sections, children }: { sections: Section[]; children: ReactNode }) {
  return (
    <div className="@container px-4 py-4">
      <div className={cn('grid gap-6', sections.length > 0 && '@2xl:grid-cols-[7.5rem_minmax(0,1fr)]')}>
        <nav aria-label="Sections" className={cn('hidden', sections.length > 0 && '@2xl:block')}>
          <ul className="sticky top-28 -ms-2 flex flex-col">
            {sections.map(({ id, title }) => (
              <li key={id}>
                <a
                  href={`#${id}`}
                  onClick={(e) => goTo(e, id)}
                  className={cn(focusRing, 'flex min-h-8 items-center rounded-md px-2 text-sm text-muted-foreground hover:bg-muted hover:text-foreground')}
                >
                  {title}
                </a>
              </li>
            ))}
          </ul>
        </nav>
        <div className="flex min-w-0 flex-col gap-6">{children}</div>
      </div>
    </div>
  )
}

/** Settings that go together, under a heading that says what they're for. */
export function SettingsSection({
  id,
  title,
  heading: Heading = 'h3',
  hint,
  action,
  children,
}: Section & {
  // One level below the heading of what it's about
  heading?: 'h3' | 'h4'
  hint?: ReactNode
  // What changes how the section shows, at the end of its heading's line
  action?: ReactNode
  children: ReactNode
}) {
  return (
    // Clear of the panel's own heading and tabs, which stay in place over it
    <section id={id} aria-labelledby={`${id}-heading`} className="scroll-mt-28 rounded-lg border">
      <header className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2 border-b px-4 py-3">
        <div className="flex min-w-0 flex-col gap-0.5">
          <Heading id={`${id}-heading`} tabIndex={-1} className="text-[0.9375rem] font-medium outline-none">
            {title}
          </Heading>
          {hint ? <p className="text-sm text-pretty text-muted-foreground">{hint}</p> : null}
        </div>
        {action}
      </header>
      <div className="flex flex-col gap-6 px-4 py-4">{children}</div>
    </section>
  )
}
