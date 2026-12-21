import type { ReactNode } from 'react'
import type { Service, WorkloadMetrics } from '@/api/api.gen'
import { MetricChart } from '@/components/metric-chart'
import { coresUnit, formatBytes, formatCores, formatRate } from '@/lib/format'
import { usageRows } from '@/lib/metrics'
import { runningSettings, usageOf } from '@/lib/services'

/**
 * What a service's replicas used together over the range: its CPU against what each asks for, its memory against the
 * limit each has, what they received and sent, and what they hold on disk. Velrod reads each Pod once a minute.
 */
export function ServiceUsage({
  service: s,
  namespace,
  metrics,
  heading,
}: {
  service: Service
  namespace: string
  metrics?: WorkloadMetrics
  // The charts' headings' level, one below the service's
  heading?: 'h3' | 'h4'
}) {
  if (!metrics) return <p className="text-sm text-muted-foreground">Loading the readings…</p>
  const rows = usageRows(metrics, usageOf(metrics, namespace, s)?.points ?? [])
  const from = Date.parse(metrics.from)
  const to = Date.parse(metrics.to)
  const step = metrics.step * 1000
  const size = runningSettings(s)
  const replicas = Math.max(1, size.replicas)
  const cpu = (size.cpu / 1000) * replicas
  const memory = size.memory * 1024 * 1024 * replicas
  const per = replicas === 1 ? 'its replica' : `its ${replicas} replicas`
  return (
    // A card a measure, two across wherever two fit
    <div className="grid gap-4 @xl:grid-cols-2">
      <UsageCard>
        <MetricChart
          title="CPU"
          heading={heading}
          description={`What ${per} used, of the ${formatCores(cpu)}${coresUnit} asked for`}
          series={[{ key: 'cpuCores', label: 'Used', color: 'var(--chart-1)', total: cpu, unit: coresUnit }]}
          rows={rows}
          from={from}
          to={to}
          step={step}
          scale={{ least: cpu, base: 1000 }}
          format={formatCores}
        />
      </UsageCard>
      <UsageCard>
        <MetricChart
          title="Memory"
          heading={heading}
          description={`What ${per} can't free, of the ${formatBytes(memory)} limit, past which a replica is stopped`}
          series={[{ key: 'memory', label: 'Used', color: 'var(--chart-2)', total: memory }]}
          rows={rows}
          from={from}
          to={to}
          step={step}
          scale={{ least: memory, base: 1024 }}
          format={formatBytes}
        />
      </UsageCard>
      <UsageCard>
        <MetricChart
          title="Network"
          heading={heading}
          description={`What ${per} received and sent, to and from anywhere, a second`}
          series={[
            { key: 'networkReceive', label: 'Received', color: 'var(--chart-1)' },
            { key: 'networkTransmit', label: 'Sent', color: 'var(--chart-2)' },
          ]}
          rows={rows}
          from={from}
          to={to}
          step={step}
          // A thousand of the smaller unit, which ticks divide into round steps
          scale={{ least: 1000, base: 1024 }}
          format={formatRate}
        />
      </UsageCard>
      <UsageCard>
        <MetricChart
          title="Disk"
          heading={heading}
          description={`What ${per} ${replicas === 1 ? 'holds' : 'hold'} on ${replicas === 1 ? "its node's" : "their nodes'"} disk: files written outside volumes, and logs`}
          series={[{ key: 'disk', label: 'Used', color: 'var(--chart-3)' }]}
          rows={rows}
          from={from}
          to={to}
          step={step}
          scale={{ least: 1000 * 1024, base: 1024 }}
          format={formatBytes}
        />
      </UsageCard>
    </div>
  )
}

// One measure's chart, in a card of its own
const UsageCard = ({ children }: { children: ReactNode }) => (
  <div className="min-w-0 rounded-xl border bg-card p-4 text-card-foreground shadow-xs">{children}</div>
)
