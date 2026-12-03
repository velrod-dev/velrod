import { Link, createFileRoute } from '@tanstack/react-router'
import { NetworkIcon } from 'lucide-react'
import { buttonVariants } from '@/components/ui/button'
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from '@/components/ui/empty'

export const Route = createFileRoute('/clusters/')({
  staticData: { title: 'Clusters' },
  head: () => ({ meta: [{ title: 'Clusters | Velrod' }] }),
  component: ClustersPage,
})

function ClustersPage() {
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
          Point Velrod at a machine it can reach over SSH. It checks the machine and bootstraps the
          Kubernetes control plane for you.
        </EmptyDescription>
      </EmptyHeader>
      <EmptyContent>
        <Link to="/clusters/new" className={buttonVariants()}>
          Create cluster
        </Link>
      </EmptyContent>
    </Empty>
  )
}
