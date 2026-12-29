import { MarkerType, type Edge } from '@xyflow/react'
import type { ServicePosition } from '@/api/api.gen'
import { cardWidth } from '@/lib/canvas'

// A card as lines see it: where it is, and how tall with its volumes
export type Box = ServicePosition & { height: number }
// With which others its service uses
export type Card = { id: string; box: Box; uses: string[] }

type Point = ServicePosition

// The sides of a card, by the way out of each
const sides = [
  { dx: 1, dy: 0 },
  { dx: -1, dy: 0 },
  { dx: 0, dy: 1 },
  { dx: 0, dy: -1 },
]
type Side = (typeof sides)[number]

// How far lines keep from cards they go around, which is half the gap new cards are placed with
const clear = 32
// Lines that go one way meet a side this far to one side of its middle, and those that go the other as far to the other, so
// one that arrives never passes for one that leaves
const apart = 14
// As much longer as a line may be to save a corner, and to pass behind no card, where it would read as that card's
const cornerCost = 48
const hiddenCost = 100_000

// Where a line that goes the way (dx, dy) meets a card's side
const meets = (b: Box, side: Side, dx: number, dy: number): Point =>
  side.dx !== 0
    ? { x: b.x + (side.dx > 0 ? cardWidth : 0), y: b.y + b.height / 2 - apart * dx }
    : { x: b.x + cardWidth / 2 + apart * dy, y: b.y + (side.dy > 0 ? b.height : 0) }

/**
 * A line from one card to another, as the corners of an SVG path: straight where they face each other, or else straight
 * pieces with square corners, as short as it can be with few corners and behind no card.
 */
export function route(from: Box, to: Box, cards: Box[]): Point[] {
  // The nearest lanes first, as a short way found early spares looking at the longer ones
  const near = (at: number) => (a: number, b: number) => Math.abs(a - at) - Math.abs(b - at)
  const xs = cards.flatMap((c) => [c.x - clear, c.x + cardWidth + clear]).sort(near((from.x + to.x + cardWidth) / 2))
  const ys = cards.flatMap((c) => [c.y - clear, c.y + c.height + clear]).sort(near((from.y + from.height / 2 + to.y + to.height / 2) / 2))
  let best: Point[] = []
  let least = Infinity
  const consider = (points: Point[]) => {
    const line = corners(points)
    if (!line) return
    let costs = (line.length - 2) * cornerCost
    for (let i = 1; i < line.length; i++) costs += Math.abs(line[i].x - line[i - 1].x) + Math.abs(line[i].y - line[i - 1].y)
    if (costs >= least) return
    for (let i = 1; i < line.length; i++) costs += hiddenCost * cards.filter((c) => crosses(line[i - 1], line[i], c)).length
    if (costs < least) [best, least] = [line, costs]
  }

  for (const a of sides) {
    for (const b of sides) {
      const start = meets(from, a, a.dx, a.dy)
      const end = meets(to, b, -b.dx, -b.dy)
      const facing = a.dx === -b.dx && a.dy === -b.dy
      if (facing) {
        const straight = level(from, to, start, end, a)
        if (straight) consider(straight)
        // One jog halfway, however little room there is between them
        const half = { x: (start.x + end.x) / 2, y: (start.y + end.y) / 2 }
        consider(a.dx !== 0 ? [start, { x: half.x, y: start.y }, { x: half.x, y: end.y }, end] : [start, { x: start.x, y: half.y }, { x: end.x, y: half.y }, end])
      }
      // Out of one and into the other, by way of a corner, or of any lane beside a card
      const out = { x: start.x + a.dx * clear, y: start.y + a.dy * clear }
      const into = { x: end.x + b.dx * clear, y: end.y + b.dy * clear }
      const across = Math.abs(into.x - out.x) + 2 * clear
      const down = Math.abs(into.y - out.y) + 2 * clear
      for (const x of [out.x, into.x, ...xs]) {
        if (Math.abs(x - out.x) + Math.abs(x - into.x) + down < least) consider([start, out, { x, y: out.y }, { x, y: into.y }, into, end])
      }
      for (const y of [out.y, into.y, ...ys]) {
        if (Math.abs(y - out.y) + Math.abs(y - into.y) + across < least) consider([start, out, { x: out.x, y }, { x: into.x, y }, into, end])
      }
    }
  }
  return best
}

// One straight line between two sides that face each other, where the cards overlap enough for both to have it well off
// their corners
function level(from: Box, to: Box, start: Point, end: Point, a: Side): Point[] | undefined {
  const inset = 24
  if (a.dx !== 0) {
    const y = Math.min(Math.max((start.y + end.y) / 2, Math.max(from.y, to.y) + inset), Math.min(from.y + from.height, to.y + to.height) - inset)
    return y >= Math.max(from.y, to.y) + inset ? [{ x: start.x, y }, { x: end.x, y }] : undefined
  }
  const x = Math.min(Math.max((start.x + end.x) / 2, Math.max(from.x, to.x) + inset), Math.min(from.x, to.x) + cardWidth - inset)
  return x >= Math.max(from.x, to.x) + inset ? [{ x, y: start.y }, { x, y: end.y }] : undefined
}

// The points a line turns at, with its ends, or none for one that turns back on itself
function corners(points: Point[]) {
  const line: Point[] = []
  for (const p of points) {
    const [before, last] = line.slice(-2).length === 2 ? line.slice(-2) : [undefined, line.at(-1)]
    if (last && last.x === p.x && last.y === p.y) continue
    if (before && last && ((before.x === last.x && last.x === p.x) || (before.y === last.y && last.y === p.y))) {
      if ((last.x - before.x) * (p.x - last.x) < 0 || (last.y - before.y) * (p.y - last.y) < 0) return undefined
      line.pop()
    }
    line.push(p)
  }
  return line
}

// Whether a card hides some of the piece between two points
const crosses = (p: Point, q: Point, c: Box) =>
  Math.max(p.x, q.x) > c.x && Math.min(p.x, q.x) < c.x + cardWidth && Math.max(p.y, q.y) > c.y && Math.min(p.y, q.y) < c.y + c.height

export type ServiceLink = Edge<{ path: string; open: boolean }, 'uses'>

/**
 * A line from each card to those its service uses, stronger for the open one's. They say nothing a card doesn't in words, so
 * they're for the eyes alone, and never in the way of the mouse.
 */
export function linksOf(cards: Card[], open?: string): ServiceLink[] {
  return cards.flatMap((c) => c.uses.flatMap((id) => linkOf(cards, c.id, id, open) ?? []))
}

/** The lines, with those of the cards that move now, by their IDs, drawn anew to where they are. The rest wait until that's over. */
export const movedLinks = (links: ServiceLink[], cards: Card[], moving: Set<string>, open?: string): ServiceLink[] =>
  moving.size === 0 ? links : links.map((l) => (moving.has(l.source) || moving.has(l.target) ? (linkOf(cards, l.source, l.target, open) ?? l) : l))

function linkOf(cards: Card[], source: string, target: string, open?: string): ServiceLink | undefined {
  const [from, to] = [source, target].map((id) => cards.find((c) => c.id === id)?.box)
  if (!from || !to) return undefined
  return {
    id: `${source} ${target}`,
    type: 'uses',
    source,
    target,
    data: { path: `M${route(from, to, cards.map((c) => c.box)).map((p) => `${p.x},${p.y}`).join(' L')}`, open: open === source || open === target },
    markerEnd: { type: MarkerType.ArrowClosed, color: 'var(--muted-foreground)', markerUnits: 'userSpaceOnUse', width: 22, height: 22 },
    focusable: false,
    selectable: false,
    className: 'pointer-events-none',
    domAttributes: { 'aria-hidden': true },
  }
}
