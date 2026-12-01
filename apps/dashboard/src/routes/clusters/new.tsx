import { createFileRoute } from '@tanstack/react-router'
import { PageTitle } from '@/components/page-title'

export const Route = createFileRoute('/clusters/new')({
  head: () => ({ meta: [{ title: 'Create cluster | Yore' }] }),
  component: NewClusterPage,
})

function NewClusterPage() {
  return (
    <div className="flex max-w-2xl flex-col gap-2">
      <PageTitle>Create cluster</PageTitle>
      <p className="text-muted-foreground">
        Yore connects to your control plane machine over SSH, checks that it meets the
        requirements, and bootstraps Kubernetes with kubeadm.
      </p>
    </div>
  )
}
