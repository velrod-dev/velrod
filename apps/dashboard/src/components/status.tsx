import { CircleXIcon, ClockIcon } from 'lucide-react'
import type { ReactNode } from 'react'
import { When } from '@/components/when'
import { finishedFormat } from '@/lib/format'

export type Status = { icon: ReactNode; title: string; text?: ReactNode }

// What Velrod's reading of a node or cluster, named name, says before how it is: that Velrod can't read it, and why,
// or that it isn't reading it now, as it reads one only while of says, such as "a node while its cluster is set up";
// undefined while it reads it
export function readingStatus(
  name: string,
  read: { collected: boolean; readAt?: string; problem?: string; problemSince?: string },
  of: string,
): Status | undefined {
  const lastRead = read.readAt ? <When time={read.readAt} /> : null
  if (read.problem) {
    return {
      icon: <CircleXIcon aria-hidden="true" className="size-4 text-destructive" />,
      title: `Velrod can't read ${name}`,
      text: (
        <>
          {read.problem} {read.problemSince ? <>It has tried since {finishedFormat.format(new Date(read.problemSince))}.</> : null}{' '}
          {lastRead ? <>Below is what it last read, {lastRead}.</> : null}
        </>
      ),
    }
  }
  if (!read.collected) {
    return {
      icon: <ClockIcon aria-hidden="true" className="size-4 text-muted-foreground" />,
      title: `Velrod isn't reading ${name} now`,
      text: (
        <>
          It reads {of}. Below is what it last read{lastRead ? <>, {lastRead}</> : null}.
        </>
      ),
    }
  }
  return undefined
}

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
