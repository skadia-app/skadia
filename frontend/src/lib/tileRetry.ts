// The map library does not ask again for a tile that failed. The Skadia server
// names a time when it has too much to do or waits for a map server; its tiles
// are then requested once more.
import type { ErrorEvent, Map as MapLibreMap } from 'maplibre-gl'
import { isAuthenticatedTilePath } from '@/lib/mapRequestTransform'

/** Longer waits are not worth it: moving the map asks again anyway. */
const LONGEST_WAIT_S = 60
/** The tiles of a map fail together; asked for again together they would again be too many. */
const SPREAD_MS = 2_000

/** The part of a tile of the map library that is used here. */
export interface FailedTile {
  state: string
  /** The image of a raster tile, also a former one while a newer one is loading. */
  texture?: unknown
  /** 0 when no longer on the map. */
  uses: number
  tileID: { canonical: { z: number; x: number; y: number } }
}

/** What the map library sends with the error of a tile; its types only have `error`. */
export interface TileErrorEvent extends ErrorEvent {
  error: Error & { status?: number; url?: string; body?: Blob }
  sourceId?: string
  tile?: FailedTile
}

/** True while a tile that failed leaves a gap on the map. */
export const leavesGap = ({ state, uses }: FailedTile): boolean => state === 'errored' && uses > 0

/**
 * Keeps the image of a tile when a newer one could not be loaded. The map
 * library asks for it when the old one expires, and would show nothing then.
 */
export function keepImage(tile: FailedTile): void {
  if (tile.state === 'errored' && tile.texture) tile.state = 'loaded'
}

/** Seconds after which the server wants to be asked again, null when it does not say. */
async function retryAfter({ status, url, body }: TileErrorEvent['error']): Promise<number | null> {
  if ((status !== 429 && status !== 504) || !url || !isAuthenticatedTilePath(url)) return null
  try {
    const { retry_after: seconds } = JSON.parse((await body?.text()) ?? '') as { retry_after?: unknown }
    return typeof seconds === 'number' && seconds >= 0 && seconds <= LONGEST_WAIT_S ? seconds : null
  } catch {
    return null
  }
}

/** Requests a failed tile of the Skadia server once more after the time the server names. */
export function retryTiles(map: MapLibreMap): void {
  const retried = new WeakSet<FailedTile>()
  /** The failed tiles on the map, which can show the same tile twice next to each other. */
  const failed = new Set<FailedTile>()
  const timers = new Set<ReturnType<typeof setTimeout>>()
  let removed = false

  function forgetOthers() {
    for (const tile of failed) if (!leavesGap(tile)) failed.delete(tile)
  }

  function retry(sourceId: string, tile: FailedTile) {
    forgetOthers()
    const source = map.getSource(sourceId)
    // The map may show other layers by now, or has loaded the tile itself.
    if (!source || !failed.has(tile)) return
    map.refreshTiles(sourceId, [tile.tileID.canonical])
    if (source.type !== 'raster') return
    // The map library now takes these tiles for old ones that can be drawn until
    // the new image is there. They have no image, and drawing would fail.
    for (const requested of failed) if (requested.state === 'expired') requested.state = 'loading'
  }

  map.on('error', async (event: ErrorEvent) => {
    // The map library reports only errors nobody listens to.
    console.error(event.error)
    const { error, sourceId, tile } = event as TileErrorEvent
    if (!sourceId || !tile) return
    forgetOthers()
    failed.add(tile)
    if (retried.has(tile)) return
    const seconds = await retryAfter(error)
    if (seconds === null || removed) return
    retried.add(tile)
    const timer = setTimeout(
      () => {
        timers.delete(timer)
        retry(sourceId, tile)
      },
      seconds * 1000 + Math.random() * SPREAD_MS,
    )
    timers.add(timer)
  })
  map.on('remove', () => {
    removed = true
    timers.forEach(clearTimeout)
  })
}
