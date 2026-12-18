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
