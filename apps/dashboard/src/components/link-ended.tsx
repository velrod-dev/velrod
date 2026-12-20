import { Link } from '@tanstack/react-router'
import { AuthLayout } from '@/components/auth-layout'

/** A link Velrod made that's missing its token, or has ended, with what to do and a way to sign in instead. */
export function LinkEnded({ title, intro, signIn }: { title: string; intro: string; signIn: string }) {
  return (
    <AuthLayout title={title} intro={intro}>
      <p className="text-sm text-muted-foreground">
        {signIn}{' '}
        <Link
          to="/sign-in"
          className="rounded-sm font-medium text-foreground underline underline-offset-4 outline-none focus-visible:outline-hidden focus-visible:ring-3 focus-visible:ring-ring"
        >
          Sign in
        </Link>
      </p>
    </AuthLayout>
  )
}
