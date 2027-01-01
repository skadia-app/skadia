// The map library only reports an image it cannot read. So one tile in the
// middle of the map is loaded separately to tell why a map stays empty.
import type { MapLayer, UserMapLayer } from '@/api/mapLayers'
import { RADAR_STORE, radarTime } from './radar/images'
import { layerArea, tilesInArea } from '@/lib/mapLayerArea'
import { layerTileSize } from '@/lib/mapLayerSource'
import { lowestTileZoom, withTime } from '@/lib/tileTemplate'
import { shownTileZoom, testTileAddress, testTileFor, type TileTestResult } from '@/lib/tileTest'

/** `unknown` when the map shows nothing in its middle for another reason. */
export type TimeCheck = 'shown' | 'no_data' | 'failed' | 'unknown'

/** The images of the map come first, so a slow service answers late. */
const PATIENCE_MS = 60_000

/** Services answer with a text or an error of the request when they have no image for a time. */
const isWithoutData = (result: TileTestResult): boolean =>
  result.kind === 'no_image' ||
  result.kind === 'no_tile' ||
  // These two are about the access, not about the time.
  (result.kind === 'refused' && result.status !== 401 && result.status !== 403)

export async function checkRadarTime(time: string, signal: AbortSignal): Promise<TimeCheck> {
  // A cached image can outlive its entry in the rolling archive.
  if (!radarTime(time)) return 'no_data'
  try {
    const result = await fetch(RADAR_STORE + time, {
      method: 'HEAD',
      credentials: 'omit',
      referrerPolicy: 'no-referrer',
      redirect: 'error',
      cache: 'no-store',
      signal: AbortSignal.any([signal, AbortSignal.timeout(15000)]),
    })
    if (result.status === 404 || result.status === 410) return 'no_data'
    return result.ok ? 'shown' : 'failed'
  } catch {
    return signal.aborted ? 'unknown' : 'failed'
  }
}

/** Whether an overlay has an image for `time` in the middle of the main map. */
export async function checkOverlayTime(
  layer: MapLayer | UserMapLayer,
  time: string,
  signal: AbortSignal,
): Promise<TimeCheck> {
  if (layer.source_kind === 'radar_composite') return checkRadarTime(time, signal)
  const template = withTime(layer.url_template ?? '', time)
  const tileSize = layerTileSize(layer)
  const tile = testTileFor(template, {
    minZoom: layer.min_zoom ?? null,
    maxZoom: layer.max_zoom ?? null,
    tileSize,
    area: null,
  })
  if (tile === null || shownTileZoom(tileSize) < lowestTileZoom(template, layer.min_zoom)) return 'unknown'
  const covered = tilesInArea(layerArea(layer), tile.z)
  const { x, y } = tile
  if (x < covered.left || x > covered.right || y < covered.top || y > covered.bottom) return 'unknown'
  const result = await testTileAddress(template, tile, tileSize, signal, PATIENCE_MS)
  if (result === null) return 'unknown'
  if (result.kind === 'image') return 'shown'
  return isWithoutData(result) ? 'no_data' : 'failed'
}
