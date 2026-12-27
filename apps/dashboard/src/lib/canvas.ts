import { MarkerType, type Edge } from '@xyflow/react'
import type { ServicePosition } from '@/api/api.gen'

// The canvas' grid, and its cards' size and spacing, which the server places new services by
export const grid = 16
export const cardWidth = 288
export const cardHeight = 208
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

// A card as lines see it: where it is, and which others its service uses
export type Card = { id: string; position: ServicePosition; uses: string[] }

// The sides of a card, by where on it lines meet them and which way they leave
const sides = [
  { x: cardWidth, y: cardHeight / 2, dx: 1, dy: 0 },
  { x: 0, y: cardHeight / 2, dx: -1, dy: 0 },
  { x: cardWidth / 2, y: cardHeight, dx: 0, dy: 1 },
  { x: cardWidth / 2, y: 0, dx: 0, dy: -1 },
]
// Lines leave a side this far to one side of its middle, and arrive as far to the other, so two never pass for one
const apart = 14

// How far lines go straight out of a side before they turn, as a share of the way: a little, or enough to get around a card
const bends = [0.2, 0.4]

/**
 * A curve from one card to another, as an SVG path: of those between any side of each, the shortest of those that pass
 * behind the fewest cards, as one that does reads as that card's.
 */
export function route(from: ServicePosition, to: ServicePosition, cards: ServicePosition[]) {
  const curves = sides.flatMap((a) =>
    sides.flatMap((b) => {
      const start = { x: from.x + a.x - apart * Math.abs(a.dy), y: from.y + a.y - apart * Math.abs(a.dx) }
      const end = { x: to.x + b.x + apart * Math.abs(b.dy), y: to.y + b.y + apart * Math.abs(b.dx) }
      const way = Math.hypot(end.x - start.x, end.y - start.y)
      return bends.map((bend): Curve => {
        const reach = Math.max(32, way * bend)
        return [start, { x: start.x + a.dx * reach, y: start.y + a.dy * reach }, { x: end.x + b.dx * reach, y: end.y + b.dy * reach }, end]
      })
    }),
  )
  const costs = curves.map((c) => cost(c, cards))
  return curves[costs.indexOf(Math.min(...costs))].map(({ x, y }, i) => `${['M', ' C', ' ', ' '][i]}${x},${y}`).join('')
}

// A cubic Bézier curve's two ends, with its two control points between them
type Curve = [ServicePosition, ServicePosition, ServicePosition, ServicePosition]

// A curve's length, with far more on top for each step of it that a card hides
function cost([a, b, c, d]: Curve, cards: ServicePosition[]) {
  const steps = 24
  let total = 0
  let last = a
  for (let i = 1; i <= steps; i++) {
    const t = i / steps
    const on = (axis: 'x' | 'y') =>
      (1 - t) ** 3 * a[axis] + 3 * (1 - t) ** 2 * t * b[axis] + 3 * (1 - t) * t ** 2 * c[axis] + t ** 3 * d[axis]
    const at = { x: on('x'), y: on('y') }
    const hidden = i < steps && cards.some((k) => at.x > k.x && at.x < k.x + cardWidth && at.y > k.y && at.y < k.y + cardHeight)
    total += Math.hypot(at.x - last.x, at.y - last.y) + (hidden ? 10_000 : 0)
    last = at
  }
  return total
}

export type ServiceLink = Edge<{ path: string; open: boolean }, 'uses'>

/**
 * A line from each card to those its service uses, stronger for the open one's. They say nothing a card doesn't in words, so
 * they're for the eyes alone, and never in the way of the mouse.
 */
export function linksOf(cards: Card[], open?: string): ServiceLink[] {
  const at = new Map(cards.map((c) => [c.id, c.position]))
  const all = [...at.values()]
  return cards.flatMap((c) =>
    c.uses.flatMap((id) => {
      const to = at.get(id)
      if (!to) return []
      return {
        id: `${c.id} ${id}`,
        type: 'uses' as const,
        source: c.id,
        target: id,
        data: { path: route(c.position, to, all), open: open === c.id || open === id },
        markerEnd: { type: MarkerType.ArrowClosed, color: 'var(--muted-foreground)', markerUnits: 'userSpaceOnUse', width: 22, height: 22 },
        focusable: false,
        selectable: false,
        className: 'pointer-events-none',
        domAttributes: { 'aria-hidden': true },
      }
    }),
  )
}
