import { CircleCheckIcon, CircleDashedIcon, CircleXIcon, LoaderCircleIcon, TriangleAlertIcon } from 'lucide-react'
import type { ReactNode } from 'react'
import type { State, Tone } from '@/lib/states'
import { cn } from '@/lib/utils'

const iconClass = 'size-4 shrink-0'

const icons: Record<Tone, ReactNode> = {
  ok: <CircleCheckIcon aria-hidden="true" className={cn(iconClass, 'text-success')} />,
  warning: <TriangleAlertIcon aria-hidden="true" className={cn(iconClass, 'text-warning')} />,
  bad: <CircleXIcon aria-hidden="true" className={cn(iconClass, 'text-destructive')} />,
  busy: <LoaderCircleIcon aria-hidden="true" className={cn(iconClass, 'text-muted-foreground motion-safe:animate-spin')} />,
  idle: <CircleDashedIcon aria-hidden="true" className={cn(iconClass, 'text-muted-foreground')} />,
}

// A tone's icon, which never says it alone, so it's hidden
export const ToneIcon = ({ tone }: { tone: Tone }) => icons[tone]

// A state as its icon and its word or two
export function StateBadge({ state }: { state: State }) {
  return (
    <span className="inline-flex items-center gap-1.5">
      {icons[state.tone]}
      {state.label}
    </span>
  )
}
