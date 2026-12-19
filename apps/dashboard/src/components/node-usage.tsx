import type { NodeSummary } from '@/api/api.gen'
import { UsageMeter } from '@/components/usage-meter'
import { formatShare } from '@/lib/format'
import { nearlyFull } from '@/lib/states'
import { usageShare, type Usage } from '@/lib/usage'

// A usage as its meter and share, over its amounts
export function UsageCell({ usage }: { usage?: Usage }) {
  if (!usage) return <span className="text-muted-foreground">No reading</span>
  const share = usageShare(usage)
  if (share === undefined) return <span className="tabular-nums">{usage.text}</span>
  return (
    <span className="flex flex-col gap-0.5 @max-xl:items-end">
      <UsageMeter share={share} warning={usage.warns && share >= nearlyFull}>
        <span className="tabular-nums">{formatShare(share)}</span>
      </UsageMeter>
      {/* Wraps around its "of" where the column is narrow, as a number never leaves its unit */}
      <span className="text-xs whitespace-normal text-muted-foreground tabular-nums">{usage.text}</span>
    </span>
  )
}

// How many Pods run on it, of as many as it takes
export function PodsCell({ summary }: { summary: NodeSummary }) {
  if (summary.pods === undefined) return <span className="text-muted-foreground">No reading</span>
  const max = summary.health.kubernetes?.allocatable.pods
  return <span className="tabular-nums">{max ? `${summary.pods} of ${max}` : summary.pods}</span>
}
