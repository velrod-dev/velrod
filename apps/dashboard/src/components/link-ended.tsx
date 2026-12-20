import { Link } from '@tanstack/react-router'
import { AuthLayout } from '@/components/auth-layout'
import { textLink } from '@/lib/styles'
import { cn } from '@/lib/utils'

/** A link Velrod made that's missing its token, or has ended, with what to do and a way to sign in instead. */
export function LinkEnded({ title, intro, signIn }: { title: string; intro: string; signIn: string }) {
  return (
    <AuthLayout title={title} intro={intro}>
      <p className="text-sm text-muted-foreground">
        {signIn}{' '}
        <Link
          to="/sign-in"
          className={cn(textLink(true), 'font-medium text-foreground')}
        >
          Sign in
        </Link>
      </p>
    </AuthLayout>
  )
}
