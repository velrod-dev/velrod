import { createFileRoute } from '@tanstack/react-router'
import { NotFound } from '@/components/not-found'

// Any other path, so it gets the same check for a session, and says so in the same layout as every other page
export const Route = createFileRoute('/_signed-in/$')({
  staticData: { title: 'Page not found' },
  component: NotFound,
})
