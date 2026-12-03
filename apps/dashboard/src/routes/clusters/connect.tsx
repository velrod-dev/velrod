import { Link, createFileRoute } from '@tanstack/react-router'
import { PlugIcon } from 'lucide-react'
import { buttonVariants } from '@/components/ui/button'
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from '@/components/ui/empty'

export const Route = createFileRoute('/clusters/connect')({
  staticData: { title: 'Connect existing cluster' },
  head: () => ({ meta: [{ title: 'Connect existing cluster | Velrod' }] }),
  component: ConnectClusterPage,
})

function ConnectClusterPage() {
  return (
    <Empty className="border border-dashed">
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <PlugIcon aria-hidden="true" />
        </EmptyMedia>
        <EmptyTitle>
          <h2>Not available yet</h2>
        </EmptyTitle>
        <EmptyDescription>
          Connecting a cluster that Velrod didn't create isn't supported yet. Velrod can create one for you with
          kubeadm instead.
        </EmptyDescription>
      </EmptyHeader>
      <EmptyContent>
        <div className="flex flex-wrap justify-center gap-2">
          <Link to="/clusters" className={buttonVariants({ variant: 'outline' })}>
            Back to clusters
          </Link>
          <Link to="/clusters/new" className={buttonVariants()}>
            Create cluster
          </Link>
        </div>
      </EmptyContent>
    </Empty>
  )
}
