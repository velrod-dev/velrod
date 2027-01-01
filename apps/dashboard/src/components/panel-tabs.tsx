import { Link } from '@tanstack/react-router'
import { useEffect, useRef } from 'react'
import { Deploy } from '@/components/operate'
import { serviceTabs, type ServiceTab } from '@/lib/services'
import { tabClass } from '@/lib/styles'

const tabLabels: Record<ServiceTab, string> = {
  overview: 'Overview',
  releases: 'Releases',
  metrics: 'Metrics',
  logs: 'Logs',
  variables: 'Variables',
  volumes: 'Volumes',
  settings: 'Settings',
}

/**
 * A service's tabs, the same while it's added as once it's there. They're links, so each is a URL to share. First is the one
 * that shows when the URL names none.
 */
export function PanelTabs({
  projectId,
  label,
  tabs = serviceTabs,
  shown,
  first,
}: {
  projectId: string
  label: string
  tabs?: readonly ServiceTab[]
  shown: ServiceTab
  first: ServiceTab
}) {
  // Where they don't all fit, the one that shows may be past the edge, as from a link to it
  const listRef = useRef<HTMLUListElement>(null)
  useEffect(() => {
    listRef.current?.querySelector('[aria-current=page]')?.scrollIntoView({ block: 'nearest', inline: 'center' })
  }, [shown])
  return (
    <nav aria-label={label} className="border-b px-1">
      {/* Wider than a phone, so it scrolls, fading at each edge with more beyond, as the guide's tabs do */}
      <ul ref={listRef} className="scroll-fade-x flex scroll-px-10 overflow-x-auto supports-[animation-timeline:scroll()]:[scrollbar-width:none]">
        {tabs.map((t) => {
          const link = (
            <li key={t} className="shrink-0">
              <Link
                to="/projects/$projectId"
                params={{ projectId }}
                search={(prev) => ({ ...prev, tab: t === first ? undefined : t, release: undefined })}
                // Exactly: the first one's search is part of every other tab's, which would mark it current too
                activeOptions={{ exact: true }}
                aria-current={t === shown ? 'page' : undefined}
                className={tabClass}
              >
                {tabLabels[t]}
              </Link>
            </li>
          )
          return t === 'settings' ? <Deploy key={t}>{link}</Deploy> : link
        })}
      </ul>
    </nav>
  )
}
