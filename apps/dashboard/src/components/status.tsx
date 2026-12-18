import type { ReactNode } from 'react'
import type { Status } from '@/lib/reading-status'

// A status as a line: its icon, its title, and what it says more under it
export function StatusLine({ status }: { status: Status }) {
  return (
    <div className="flex items-start gap-1.5 text-sm">
      <span className="mt-0.5 shrink-0">{status.icon}</span>
      <div className="min-w-0">
        <p className="font-medium">{status.title}</p>
        {status.text ? <p className="text-muted-foreground">{status.text}</p> : null}
      </div>
    </div>
  )
}

// Terms with what each is, in as many columns as fit
export function Facts({ facts }: { facts: { term: string; value: ReactNode }[] }) {
  return (
    <dl className="grid grid-cols-[repeat(auto-fit,minmax(11rem,1fr))] gap-x-6 gap-y-3 text-sm">
      {facts.map(({ term, value }) => (
        <div key={term} className="flex min-w-0 flex-col gap-0.5">
          <dt className="text-muted-foreground">{term}</dt>
          <dd className="tabular-nums">{value}</dd>
        </div>
      ))}
    </dl>
  )
}
