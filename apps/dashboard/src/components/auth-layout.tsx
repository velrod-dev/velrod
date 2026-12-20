import { ViewTransition, type ReactNode } from 'react'
import { ColorSchemeToggle } from '@/components/color-scheme-toggle'
import { VelrodLogo } from '@/components/velrod-logo'
import { MAIN_CONTENT_ID } from '@/lib/landmarks'

// A page before signing in: one card, with the logo and heading in a row at its top and a short form below, near the
// top on phones so the keyboard leaves the submit button in view, and centered on larger screens
export function AuthLayout({ title, intro, children }: { title: string; intro?: ReactNode; children?: ReactNode }) {
  return (
    <div className="relative flex min-h-dvh flex-col items-center px-4 pt-12 pb-8 sm:justify-center sm:pt-8">
      <ColorSchemeToggle className="absolute inset-e-3 top-3" />
      <main className="w-full max-w-sm">
        {/* The card grows or shrinks to what it holds as one box, as when a form's steps swipe inside it */}
        <ViewTransition default="auth-card">
          <div className="flex flex-col gap-6 rounded-lg border bg-card p-6 text-card-foreground shadow-sm max-sm:p-5">
            {/* Glides with the card's top, apart from the card, whose snapshot stretches */}
            <ViewTransition>
              <div className="flex flex-col gap-2">
                <div className="flex items-center gap-3">
                  <VelrodLogo className="size-8 shrink-0" />
                  {/* Focusable from script, like every page's heading: the skip link moves focus here */}
                  <h1
                    id={MAIN_CONTENT_ID}
                    tabIndex={-1}
                    className="min-w-0 text-lg font-semibold tracking-tight text-balance"
                  >
                    {title}
                  </h1>
                </div>
                {intro ? <p className="text-sm text-pretty text-muted-foreground">{intro}</p> : null}
              </div>
            </ViewTransition>
            {children}
          </div>
        </ViewTransition>
      </main>
    </div>
  )
}
