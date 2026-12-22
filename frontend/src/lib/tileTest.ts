// Loads one tile the way the map library does: it ignores the content type and
// cannot draw SVG. For a layer whose tiles the Skadia server loads, the answer
// says what went wrong between the two servers.
import { apiFetch } from '@/lib/auth'
import { lastCamera } from '@/lib/mapViewport'
import { NO_TILE_STATUSES } from '@/lib/offlineFallbackProbe'
import { isAuthenticatedTilePath } from '@/lib/mapRequestTransform'
import { type MapArea, tileInMiddle } from '@/lib/mapLayerArea'
import { clampTileZoom, fillTileTemplate, TILE_SIZE, type TileCoordinate } from '@/lib/tileTemplate'
import { tileAt } from '@/lib/webMercator'

const TIMEOUT_MS = 15_000
/** The Skadia server itself takes up to 40 seconds: 10 in each of two queues and 20 for the map server. */
const PROXIED_TIMEOUT_MS = 45_000

type TileAnswer =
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
  /** What only the Skadia server can tell about the map server. */
  | {
      kind:
        | 'no_answer'
        | 'certificate'
        | 'no_https'
        | 'busy'
        | 'redirect'
        | 'too_large'
        | 'not_allowed'
        | 'blocked'
        | 'secret_missing'
        | 'secret_unreadable'
    }
  /** The Skadia server itself does not answer. */
  | { kind: 'skadia_unreachable' }

export type TileTestResult = { tile: TileCoordinate } & TileAnswer

/** What the form says about the tiles of the address to test. */
export interface TestedTiles {
  minZoom: number | null
  maxZoom: number | null
  tileSize: number
  area: MapArea | null
}

/** The zoom level of the tiles that the main map showed last. */
export function shownTileZoom(tileSize: number): number {
  // The zoom of the map counts in tiles of 512 pixels, the one of smaller tiles is one higher.
  return Math.round(lastCamera().zoom) + (tileSize === TILE_SIZE ? 1 : 0)
}

/** Tile in the middle of the area, or of the section the main map showed last. */
export function testTileFor(
  template: string,
  { minZoom, maxZoom, tileSize, area }: TestedTiles,
): TileCoordinate | null {
  if (area) return tileInMiddle(area, template, minZoom, maxZoom)
  const z = clampTileZoom(shownTileZoom(tileSize), template, minZoom, maxZoom)
  return z === null ? null : tileAt(lastCamera().center, z)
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

interface TileProblem {
  code?: string
  upstream_status?: number
}

/** Why the Skadia server could not load the tile, null when it does not say. */
async function proxyFailure(response: Response): Promise<TileAnswer | null> {
  const { code, upstream_status: status = 0 } = ((await response.json().catch(() => null)) ?? {}) as TileProblem
  switch (code) {
    case 'tile_upstream_status':
      return { kind: failedStatus(status), status }
    case 'tile_upstream_no_image':
      return { kind: 'no_image', contentType: '' }
    case 'tile_upstream_timeout':
      return { kind: 'no_answer' }
    case 'tile_proxy_busy':
    case 'rate_limited':
      return { kind: 'busy' }
    case 'tile_upstream_certificate':
      return { kind: 'certificate' }
    case 'tile_upstream_no_https':
      return { kind: 'no_https' }
    case 'tile_upstream_redirect':
      return { kind: 'redirect' }
    case 'tile_upstream_too_large':
      return { kind: 'too_large' }
    case 'proxy_target_not_allowed':
      return { kind: 'not_allowed' }
    case 'proxy_target_blocked':
      return { kind: 'blocked' }
    case 'secret_missing':
    case 'secret_unreadable':
      return { kind: code }
    default:
      return null
  }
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
  patience = TIMEOUT_MS,
): Promise<TileTestResult | null> {
  const url = fillTileTemplate(template.trim(), tile, tileSize)
  if (url === null) return { kind: 'unreachable', tile }
  const proxied = isAuthenticatedTilePath(url)
  const request = new AbortController()
  const stop = () => request.abort()
  signal.addEventListener('abort', stop)
  const timer = setTimeout(stop, proxied ? PROXIED_TIMEOUT_MS : patience)
  try {
    const options: RequestInit = { cache: 'no-store', signal: request.signal }
    const response = proxied
      ? await apiFetch(url, options)
      : await fetch(url, { ...options, mode: 'cors', credentials: 'omit' })
    if (!response.ok || NO_TILE_STATUSES.has(response.status)) {
      const failure = proxied ? await proxyFailure(response) : null
      if (failure) return { ...failure, tile }
      response.body?.cancel().catch(() => {})
      return { kind: failedStatus(response.status), status: response.status, tile }
    }
    const image = await drawableImage(await response.blob(), request.signal)
    if (signal.aborted) return null
    if (request.signal.aborted) return { kind: 'unreachable', tile }
    if (image === null) return { kind: 'no_image', contentType: response.headers.get('content-type') ?? '', tile }
    return { kind: 'image', image, tile }
  } catch {
    return signal.aborted ? null : { kind: proxied ? 'skadia_unreachable' : 'unreachable', tile }
  } finally {
    clearTimeout(timer)
    signal.removeEventListener('abort', stop)
  }
}
