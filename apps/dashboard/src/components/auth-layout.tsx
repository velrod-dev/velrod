import { ViewTransition, type ReactNode } from 'react'
import { ColorSchemeToggle } from '@/components/color-scheme-toggle'
import { VelrodLogo } from '@/components/velrod-logo'
import { MAIN_CONTENT_ID } from '@/lib/landmarks'

// A page before signing in: one short form under its heading, near the top on phones so the keyboard leaves the
// submit button in view, and centered on larger screens
export function AuthLayout({ title, intro, children }: { title: string; intro?: ReactNode; children?: ReactNode }) {
  return (
    <div className="relative flex min-h-dvh flex-col items-center px-4 pt-12 pb-8 sm:justify-center sm:pt-8">
      <ColorSchemeToggle className="absolute inset-e-3 top-3" />
      <main className="flex w-full max-w-sm flex-col gap-6">
        {/* Glides to its new place when a form below it animates to another height, as it's centered with it */}
        <ViewTransition>
          <div className="flex flex-col items-center gap-3 text-center">
            <VelrodLogo className="size-9" />
            {/* Focusable from script, like every page's heading: the skip link moves focus here */}
            <h1 id={MAIN_CONTENT_ID} tabIndex={-1} className="text-xl font-semibold tracking-tight text-balance">
              {title}
            </h1>
            {intro ? <p className="text-sm text-balance text-muted-foreground">{intro}</p> : null}
          </div>
        </ViewTransition>
        {children}
      </main>
    </div>
  )
}
