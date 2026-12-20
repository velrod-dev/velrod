import { Link } from '@tanstack/react-router'
import { buttonVariants } from '@/components/ui/button'

// A page that isn't there, in place of the one asked for, with the way back
export function NotFound() {
  return (
    <div className="flex flex-col items-start gap-4">
      <p className="text-muted-foreground">The page you were looking for doesn't exist.</p>
      <Link to="/" className={buttonVariants()}>
        Back to the overview
      </Link>
    </div>
  )
}
