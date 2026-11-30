import { useEffect } from 'react'
import { MoonIcon, SunIcon } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { syncColorSchemeAcrossTabs, toggleColorScheme } from '@/lib/color-scheme'

export function ColorSchemeToggle() {
  useEffect(() => syncColorSchemeAcrossTabs(), [])

  // Both states are always rendered; CSS shows the one matching the current scheme, so no React state is needed
  return (
    <Button variant="ghost" size="icon" onClick={toggleColorScheme}>
      <span className="contents dark:hidden">
        <SunIcon aria-hidden="true" />
        <span className="sr-only">Switch to dark theme</span>
      </span>
      <span className="hidden dark:contents">
        <MoonIcon aria-hidden="true" />
        <span className="sr-only">Switch to light theme</span>
      </span>
    </Button>
  )
}
