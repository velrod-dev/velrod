import { createFileRoute } from '@tanstack/react-router'
import { Button } from '@/components/ui/button'

export const Route = createFileRoute('/')({
  component: Home,
})

function Home() {
  return (
    <div className="flex min-h-svh flex-col items-center justify-center">
      <div className="flex flex-wrap items-center justify-center gap-2">
        <Button>Create cluster</Button>
        <Button variant="secondary">Secondary</Button>
        <Button variant="outline">Outline</Button>
        <Button variant="ghost">Ghost</Button>
        <Button variant="destructive">Delete cluster</Button>
        <Button variant="link">Link</Button>
      </div>
    </div>
  )
}
