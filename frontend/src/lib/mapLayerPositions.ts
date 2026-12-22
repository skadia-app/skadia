import type { MapLayer } from '@/api/mapLayers'

type Positioned = Pick<MapLayer, 'id' | 'sort_order'>

/** The largest position the API accepts. */
const MAX_POSITION = 2_000_000_000

/** Layers of one kind in the order of their positions, like the API lists them. */
export const inOrder = <Layer extends Positioned>(layers: readonly Layer[]): Layer[] =>
  [...layers].sort((a, b) => a.sort_order - b.sort_order || a.id - b.id)

/** The position of a new layer, which comes after all others. */
export const lastPosition = (layers: readonly Positioned[]): number =>
  Math.min(Math.max(-1, ...layers.map(layer => layer.sort_order)) + 1, MAX_POSITION)

/**
 * The positions to save so that the layers have the given order. They share out
 * the positions they have. Layers may share one; those that then need another
 * one come along.
 */
export function changedPositions(layers: readonly Positioned[]): Positioned[] {
  const free = inOrder(layers).map(layer => layer.sort_order)
  let last = Number.NEGATIVE_INFINITY
  return layers
    .map(({ id, sort_order: before }, i) => {
      last = Math.max(free[i], last + 1)
      return { id, sort_order: last, before }
    })
    .map(layer => ({ ...layer, sort_order: layer.sort_order - Math.max(0, last - MAX_POSITION) }))
    .filter(({ sort_order, before }) => sort_order !== before)
    .map(({ id, sort_order }) => ({ id, sort_order }))
}
