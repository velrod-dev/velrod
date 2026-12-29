import type { Node } from '@xyflow/react'
import type { Service } from '@/api/api.gen'

// The canvas' grid, and its cards' size, which the server places new services by
export const grid = 16
export const cardWidth = 288
export const cardHeight = 208
// A service's volumes hang below its card, a row each, up to two: of more, the second says how many more there are
export const volumeRow = 28
export const volumeRows = (count: number) => Math.min(count, 2)
// A card's whole height, with its volumes
export const heightWith = (volumes: number) => cardHeight + volumeRows(volumes) * volumeRow

// How far a card may go, as the server keeps positions
export const canvasExtent: [[number, number], [number, number]] = [
  [-1_000_000, -1_000_000],
  [1_000_000, 1_000_000],
]

export const snap = (n: number) => Math.round(n / grid) * grid

// A service's card, as React Flow holds it
export type CardNode = Node<{ service: Service }, 'service'>
