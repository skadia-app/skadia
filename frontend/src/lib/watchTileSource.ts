import type * as maplibregl from '@/lib/maplibre'
import { leavesGap, type FailedTile, type TileErrorEvent } from '@/lib/tileRetry'

/**
 * Reports whether a source of the map is still loading and whether some of its
 * tiles are missing. Returns how to stop.
 */
export function watchTileSource(
  map: maplibregl.Map,
  id: string,
  report: (state: { loading?: boolean; incomplete?: boolean }) => void,
): () => void {
  const failed = new Set<FailedTile>()
  const update = () => {
    if (!map.getSource(id)) return
    for (const tile of failed) if (!leavesGap(tile)) failed.delete(tile)
    report({ loading: !map.isSourceLoaded(id), incomplete: failed.size > 0 })
  }
  const listeners = [
    map.on('sourcedataloading', event => {
      if (event.sourceId === id) report({ loading: true })
    }),
    map.on('sourcedata', event => {
      if (event.sourceId === id) update()
    }),
    // A tile that is no longer needed ends without data, and a tile kept in memory loads without an event.
    map.on('sourcedataabort', event => {
      if (event.sourceId === id) update()
    }),
    map.on('idle', update),
    map.on('error', event => {
      const { sourceId, tile } = event as TileErrorEvent
      if (sourceId !== id) return
      if (tile) failed.add(tile)
      report({ loading: !!map.getSource(id) && !map.isSourceLoaded(id), incomplete: true })
    }),
  ]
  return () => {
    for (const listener of listeners) listener.unsubscribe()
  }
}
