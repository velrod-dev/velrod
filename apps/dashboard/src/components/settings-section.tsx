import type { LucideIcon } from 'lucide-react'
import type { MouseEvent, ReactNode } from 'react'
import { focusRing } from '@/lib/styles'
import { cn } from '@/lib/utils'

export type Section = { id: string; title: string }

// A section as the links beside them list it, with any it's made up of listed under it
type Listed = Section & { icon?: LucideIcon; sections?: Section[] }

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
export function SettingsLayout({ sections, children }: { sections: Listed[]; children: ReactNode }) {
  return (
    <div className="@container px-4 py-4">
      <div className={cn('grid gap-6', sections.length > 0 && '@2xl:grid-cols-[fit-content(10rem)_minmax(0,1fr)]')}>
        <nav aria-label="Sections" className={cn('hidden min-w-30', sections.length > 0 && '@2xl:block')}>
          <ul className="sticky top-28 -ms-2 flex flex-col">
            {sections.map((s) => (
              <li key={s.id}>
                <SectionLink section={s} icon={s.icon} />
                {s.sections ? (
                  // Their names start where the one above them does, past its icon
                  <ul className="flex flex-col ps-6">
                    {s.sections.map((under) => (
                      <li key={under.id}>
                        <SectionLink section={under} />
                      </li>
                    ))}
                  </ul>
                ) : null}
              </li>
            ))}
          </ul>
        </nav>
        <div className="flex min-w-0 flex-col gap-6">{children}</div>
      </div>
    </div>
  )
}

function SectionLink({ section: { id, title }, icon: Icon }: { section: Section; icon?: LucideIcon }) {
  return (
    <a
      href={`#${id}`}
      onClick={(e) => goTo(e, id)}
      className={cn(focusRing, 'flex min-h-8 items-center gap-2 rounded-md px-2 py-1 text-sm text-muted-foreground hover:bg-muted hover:text-foreground')}
    >
      {Icon ? <Icon aria-hidden="true" className="size-4 shrink-0" /> : null}
      <span className="min-w-0 wrap-anywhere">{title}</span>
    </a>
  )
}

/** Settings that go together, under a heading that says what they're for. With none, it's the heading and its hint alone. */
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
  children?: ReactNode
}) {
  return (
    // Clear of the panel's own heading and tabs, which stay in place over it
    <section id={id} aria-labelledby={`${id}-heading`} className="scroll-mt-28 rounded-lg border">
      <header className={cn('flex flex-wrap items-center justify-between gap-x-4 gap-y-2 px-4 py-3', children && 'border-b')}>
        <div className="flex min-w-0 flex-col gap-0.5">
          <Heading id={`${id}-heading`} tabIndex={-1} className="text-[0.9375rem] font-medium outline-none">
            {title}
          </Heading>
          {hint ? <p className="text-sm text-pretty text-muted-foreground">{hint}</p> : null}
        </div>
        {action}
      </header>
      {children ? <div className="flex flex-col gap-6 px-4 py-4">{children}</div> : null}
    </section>
  )
}
