import { createFileRoute } from '@tanstack/react-router'

export const Route = createFileRoute('/clusters/new')({
  staticData: { title: 'Create cluster' },
  head: () => ({ meta: [{ title: 'Create cluster | Velrod' }] }),
  component: NewClusterPage,
})

function NewClusterPage() {
  return (
    <p className="max-w-2xl text-muted-foreground">
      Velrod connects to your control plane machine over SSH, checks that it meets the
      requirements, and bootstraps Kubernetes with kubeadm.
    </p>
  )
}
