import type { ReactNode } from 'react'
import type { Status } from '@/lib/reading-status'
import { cn } from '@/lib/utils'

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

// A term over what it is, in a description list
export function Fact({ term, className, children }: { term: string; className?: string; children: ReactNode }) {
  return (
    <div className={cn('flex min-w-0 flex-col gap-0.5', className)}>
      <dt className="text-muted-foreground">{term}</dt>
      <dd className="tabular-nums">{children}</dd>
    </div>
  )
}

// Terms with what each is, in as many columns as fit
export function Facts({ facts }: { facts: { term: string; value: ReactNode }[] }) {
  return (
    <dl className="grid grid-cols-[repeat(auto-fit,minmax(11rem,1fr))] gap-x-6 gap-y-3 text-sm">
      {facts.map(({ term, value }) => (
        <Fact key={term} term={term}>
          {value}
        </Fact>
      ))}
    </dl>
  )
}
