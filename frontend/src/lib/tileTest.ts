// Loads one tile of an address that is being entered and decodes it the way the
// map library does: it ignores the content type and cannot draw SVG. Requests
// carry no Skadia token, so addresses of the Skadia server itself are refused.
import { loadViewport, INITIAL_MAP_CENTER, INITIAL_MAP_ZOOM } from '@/lib/mapViewport'
import { NO_TILE_STATUSES } from '@/lib/offlineFallbackProbe'
import { type MapArea, tileInMiddle } from '@/lib/mapLayerArea'
import { clampTileZoom, fillTileTemplate, TILE_SIZE, type TileCoordinate } from '@/lib/tileTemplate'
import { tileAt } from '@/lib/webMercator'

const TIMEOUT_MS = 15_000

export type TileTestResult = { tile: TileCoordinate } & (
  | { kind: 'image'; image: Blob }
  /** The server works but has no tile here. */
  | { kind: 'no_tile'; status: number }
  /** The server has a problem of its own or too much to do. */
  | { kind: 'server_error'; status: number }
  | { kind: 'refused'; status: number }
  /** The server answered with something a map cannot draw. */
  | { kind: 'no_image'; contentType: string }
  /** No answer, or one the browser must not read. */
  | { kind: 'unreachable' }
)

/** What the form says about the tiles of the address to test. */
export interface TestedTiles {
  minZoom: number | null
  maxZoom: number | null
  tileSize: number
  area: MapArea | null
}

/** Tile in the middle of the area, or of the section the main map showed last. */
export function testTileFor(
  template: string,
  { minZoom, maxZoom, tileSize, area }: TestedTiles,
): TileCoordinate | null {
  if (area) return tileInMiddle(area, template, minZoom, maxZoom)
  const viewport = loadViewport()
  // The zoom of the map counts in tiles of 512 pixels, the one of smaller tiles is one higher.
  const shown = Math.round(viewport?.zoom ?? INITIAL_MAP_ZOOM) + (tileSize === TILE_SIZE ? 1 : 0)
  const z = clampTileZoom(shown, template, minZoom, maxZoom)
  return z === null ? null : tileAt(viewport?.center ?? INITIAL_MAP_CENTER, z)
}

function failedStatus(status: number): 'no_tile' | 'server_error' | 'refused' {
  if (NO_TILE_STATUSES.has(status)) return 'no_tile'
  return status === 429 || status >= 500 ? 'server_error' : 'refused'
}

/** Decode through an image element on browsers without createImageBitmap. */
function imageElementDecodes(image: Blob, signal: AbortSignal): Promise<boolean> {
  if (signal.aborted) return Promise.resolve(false)
  return new Promise(resolve => {
    const element = new Image()
    const url = URL.createObjectURL(image)
    let settled = false
    const finish = (decoded: boolean) => {
      if (settled) return
      settled = true
      element.onload = null
      element.onerror = null
      signal.removeEventListener('abort', abort)
      element.removeAttribute('src')
      URL.revokeObjectURL(url)
      resolve(decoded)
    }
    const abort = () => finish(false)
    element.onload = () => finish(true)
    element.onerror = abort
    signal.addEventListener('abort', abort, { once: true })
    element.src = url
  })
}

/** The image as the map would draw it, or null when it cannot. */
async function drawableImage(body: Blob, signal: AbortSignal): Promise<Blob | null> {
  const image = new Blob([body], { type: 'image/png' })
  try {
    if (typeof createImageBitmap === 'function') {
      const bitmap = await createImageBitmap(image)
      bitmap.close()
      return image
    }
    return (await imageElementDecodes(image, signal)) ? image : null
  } catch {
    return null
  }
}

/** Resolves to null when `signal` aborts the test. */
export async function testTileAddress(
  template: string,
  tile: TileCoordinate,
  tileSize: number,
  signal: AbortSignal,
): Promise<TileTestResult | null> {
  const url = fillTileTemplate(template.trim(), tile, tileSize)
  if (url === null) return { kind: 'unreachable', tile }
  const request = new AbortController()
  const stop = () => request.abort()
  signal.addEventListener('abort', stop)
  const timer = setTimeout(stop, TIMEOUT_MS)
  try {
    const response = await fetch(url, {
      mode: 'cors',
      credentials: 'omit',
      cache: 'no-store',
      signal: request.signal,
    })
    if (!response.ok || NO_TILE_STATUSES.has(response.status)) {
      response.body?.cancel().catch(() => {})
      return { kind: failedStatus(response.status), status: response.status, tile }
    }
    const image = await drawableImage(await response.blob(), request.signal)
    if (signal.aborted) return null
    if (request.signal.aborted) return { kind: 'unreachable', tile }
    if (image === null) return { kind: 'no_image', contentType: response.headers.get('content-type') ?? '', tile }
    return { kind: 'image', image, tile }
  } catch {
    return signal.aborted ? null : { kind: 'unreachable', tile }
  } finally {
    clearTimeout(timer)
    signal.removeEventListener('abort', stop)
  }
}
