import { ArchiveIcon, BoxIcon, CogIcon, DatabaseIcon, GlobeIcon, InboxIcon, SearchIcon, ZapIcon } from 'lucide-react'
import type { Service } from '@/api/api.gen'
import { serviceKind } from '@/lib/services'

// The glyph for what a service is, beside its name, which says it, so it's hidden
export function ServiceIcon({ service, className }: { service: Pick<Service, 'settings' | 'bucket'>; className?: string }) {
  const props = { 'aria-hidden': true, className } as const
  switch (serviceKind(service)) {
    case 'bucket':
      return <ArchiveIcon {...props} />
    case 'database':
      return <DatabaseIcon {...props} />
    case 'cache':
      return <ZapIcon {...props} />
    case 'queue':
      return <InboxIcon {...props} />
    case 'search':
      return <SearchIcon {...props} />
    case 'web':
      return <GlobeIcon {...props} />
    case 'worker':
      return <CogIcon {...props} />
    default:
      return <BoxIcon {...props} />
  }
}
