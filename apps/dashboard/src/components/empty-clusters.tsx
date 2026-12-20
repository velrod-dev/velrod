import { Link } from '@tanstack/react-router'
import { NetworkIcon, PlugIcon, PlusIcon } from 'lucide-react'
import { Operate } from '@/components/operate'
import { buttonVariants } from '@/components/ui/button'
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from '@/components/ui/empty'
import { useAllowed } from '@/hooks/use-allowed'
import { cn } from '@/lib/utils'

// Secondary first, so the primary action sits at the end of the row, as in dialogs
export function ClusterActions({ className }: { className?: string }) {
  return (
    <Operate>
      <div className={cn('flex flex-wrap gap-2', className)}>
        <Link to="/clusters/connect" className={buttonVariants({ variant: 'outline' })}>
          <PlugIcon aria-hidden="true" />
          Connect existing cluster
        </Link>
        <Link to="/clusters/new" className={buttonVariants()}>
          <PlusIcon aria-hidden="true" />
          Create cluster
        </Link>
      </div>
    </Operate>
  )
}

// No clusters yet, with how to add one
export function EmptyClusters() {
  const operate = useAllowed('operate')
  return (
    <Empty className="border border-dashed">
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <NetworkIcon aria-hidden="true" />
        </EmptyMedia>
        <EmptyTitle>
          <h2>No clusters yet</h2>
        </EmptyTitle>
        <EmptyDescription>
          Velrod creates Kubernetes clusters with kubeadm on apt-based Linux servers it reaches over SSH.{' '}
          {operate ? 'You can also connect a cluster you already run.' : 'An operator or admin can create one, or connect one already running.'}
        </EmptyDescription>
      </EmptyHeader>
      <Operate>
        <EmptyContent>
          <ClusterActions className="justify-center" />
        </EmptyContent>
      </Operate>
    </Empty>
  )
}
