import { useEffect } from 'react'
import { MoonIcon, SunIcon } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { syncColorSchemeAcrossTabs, toggleColorScheme } from '@/lib/color-scheme'

export function ColorSchemeToggle({ className }: { className?: string }) {
  useEffect(() => syncColorSchemeAcrossTabs(), [])

  // Both states are always rendered; CSS shows the one matching the current scheme, so no React state is needed
  return (
    <Button variant="ghost" size="icon-sm" onClick={toggleColorScheme} className={className}>
      <span className="contents dark:hidden">
        <MoonIcon aria-hidden="true" />
        <span className="sr-only">Switch to dark theme</span>
      </span>
      <span className="hidden dark:contents">
        <SunIcon aria-hidden="true" />
        <span className="sr-only">Switch to light theme</span>
      </span>
    </Button>
  )
}
