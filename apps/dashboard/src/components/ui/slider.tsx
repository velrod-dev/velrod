import type { ComponentProps, CSSProperties } from 'react'
import { cn } from '@/lib/utils'

/**
 * A native range input drawn by hand, as the .slider styles in index.css have it: what's behind the thumb is filled. It's
 * controlled, since the fill follows its value.
 */
export function Slider({
  min,
  max,
  value,
  className,
  style,
  ...props
}: { min: number; max: number; value: number } & Omit<ComponentProps<'input'>, 'type' | 'min' | 'max' | 'value'>) {
  const filled = max > min ? ((value - min) / (max - min)) * 100 : 0
  return (
    <input
      type="range"
      min={min}
      max={max}
      value={value}
      className={cn('slider', className)}
      style={{ ...style, '--slider-filled': `${filled}%` } as CSSProperties}
      {...props}
    />
  )
}
