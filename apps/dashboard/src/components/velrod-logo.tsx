import type { ComponentProps } from 'react'
import { cn } from '@/lib/utils'

// Track mark: the grooved block takes the text color and the rod in its groove takes the theme's primary red
export function VelrodLogo({ className, ...props }: ComponentProps<'svg'>) {
  return (
    <svg viewBox="4 4 40 40" aria-hidden="true" className={cn('size-6', className)} {...props}>
      <path
        fill="currentColor"
        d="M36.756 4.173A9 9 0 0 0 35 4H13A9 9 0 0 0 4 13V35A9 9 0 0 0 13 44H35A9 9 0 0 0 44 35V13A9 9 0 0 0 43.827 11.244L15.536 39.536A5 5 0 0 1 8.464 39.536A5 5 0 0 1 8.464 32.464Z"
      />
      {/* In forced colors mode the red is not guaranteed to contrast, so the rod follows the text color */}
      <path
        className="stroke-primary forced-colors:stroke-current"
        d="M12 36 L22 26"
        fill="none"
        strokeWidth={6}
        strokeLinecap="round"
      />
    </svg>
  )
}
