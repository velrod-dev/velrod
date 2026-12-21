import type { ServicePosition } from '@/api/api.gen'

// The canvas' grid, and its cards' size and spacing, which the server places new services by
export const grid = 16
export const cardWidth = 288
export const cardHeight = 192
// How far Move in a card's menu goes, as Shift with an arrow key does
export const moveStep = grid * 4
// How far a card may go, as the server keeps positions
export const canvasExtent: [[number, number], [number, number]] = [
  [-1_000_000, -1_000_000],
  [1_000_000, 1_000_000],
]

export const snap = (n: number) => Math.round(n / grid) * grid

export type Direction = 'left' | 'right' | 'up' | 'down'
const steps: Record<Direction, ServicePosition> = { left: { x: -1, y: 0 }, right: { x: 1, y: 0 }, up: { x: 0, y: -1 }, down: { x: 0, y: 1 } }

export const moved = (p: ServicePosition, d: Direction): ServicePosition => ({
  x: p.x + steps[d].x * moveStep,
  y: p.y + steps[d].y * moveStep,
})
