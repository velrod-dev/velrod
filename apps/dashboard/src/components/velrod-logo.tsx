import type { ComponentProps } from 'react'
import { cn } from '@/lib/utils'

// Keystone mark: the stones take the text color and the keystone takes the theme's primary red
export function VelrodLogo({ className, ...props }: ComponentProps<'svg'>) {
  return (
    <svg viewBox="4 5.6 40 40" aria-hidden="true" className={cn('size-6', className)} {...props}>
      <path
        fill="currentColor"
        d="M5 30 A19 19 0 0 1 8.2 19.4 L15.7 24.4 A10 10 0 0 0 14 30 Z M9.1 18.2 A19 19 0 0 1 17.4 12.2 L20.5 20.6 A10 10 0 0 0 16.1 23.8 Z M30.6 12.2 A19 19 0 0 1 38.9 18.2 L31.9 23.8 A10 10 0 0 0 27.5 20.6 Z M39.8 19.4 A19 19 0 0 1 43 30 L34 30 A10 10 0 0 0 32.3 24.4 Z M5 29.5 L14 29.5 L14 42 L5 42 Z M34 29.5 L43 29.5 L43 42 L34 42 Z"
      />
      {/* In forced colors mode the red is not guaranteed to contrast, so the keystone follows the text color */}
      <path
        className="fill-primary forced-colors:fill-current"
        d="M18.2 9.3 A21.5 21.5 0 0 1 29.8 9.3 L26.7 20.4 A10 10 0 0 0 21.3 20.4 Z"
      />
    </svg>
  )
}
