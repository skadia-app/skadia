import type { RequestParameters } from 'maplibre-gl'
import type { MapLayer } from '@/api/mapLayers'
import { getToken } from '@/lib/auth'

/** Tiles made from the geodata of the instance. */
const GEODATA_TILE_PATH = '/api/v1/tiles/'
/** Tiles of the coverage overlays. Their address already names the version of the geodata. */
const COVERAGE_TILE_PATH = '/api/v1/coverage/tiles/'
/** Tiles with notices about places. Their address already names the version of the notices. */
const NOTICE_TILE_PATH = /^\/api\/v1\/geo-notices\/(?:(?:avalanche|weather)\/)?tiles\//
/** Tiles with the own trips as others may see them. */
const SHARED_MAP_TILE_PATH = '/api/v1/shared-map/tiles/'
/** Tiles of map layers that the Skadia server loads. */
const LAYER_TILE_PATH = /^\/api\/v1\/map-layers\/(?:user\/)?\d+\/tiles\//

/** Query parameter that carries the geodata version on tile requests. */
export const GEODATA_VERSION_PARAM = 'v'

let geodataVersion: number | null = null

/**
 * Normalizes the `geodata_version` of the capabilities payload: a
 * non-negative integer, or null when the server does not report one.
 */
export function parseGeodataVersion(value: unknown): number | null {
  const n = typeof value === 'string' && value.trim() !== '' ? Number(value) : value
  return typeof n === 'number' && Number.isInteger(n) && n >= 0 ? n : null
}

/**
 * Records the geodata version from the latest capabilities response. Every
 * later tile proxy request carries it, so tile JSON and tiles leave the
 * browser cache once geodata changed on the server.
 */
export function setGeodataVersion(value: unknown): void {
  geodataVersion = parseGeodataVersion(value)
}

/**
 * Returns the absolute base URL of the authenticated tile proxy on the current
 * origin. MapLibre tile workers and TileJSON rewriting require absolute URLs.
 */
export function getTileBaseUrl(): string {
  return `${window.location.origin}/api/v1/tiles`
}

/** Returns the absolute address below which the server offers the tiles of a map layer. */
export function getLayerTileBaseUrl({ id, scope }: Pick<MapLayer, 'id' | 'scope'>): string {
  return `${window.location.origin}/api/v1/map-layers/${scope === 'user' ? 'user/' : ''}${id}/tiles`
}

function isTilePath(url: URL): boolean {
  return (
    url.origin === window.location.origin &&
    (url.pathname.startsWith(GEODATA_TILE_PATH) ||
      url.pathname.startsWith(COVERAGE_TILE_PATH) ||
      NOTICE_TILE_PATH.test(url.pathname) ||
      url.pathname.startsWith(SHARED_MAP_TILE_PATH) ||
      LAYER_TILE_PATH.test(url.pathname))
  )
}

/**
 * True for tiles of the Skadia server itself, which it gives only to signed-in
 * users: a plain image element cannot load them. Restricting it to the own
 * origin ensures that the token is never sent to the server of a map layer
 * whose address happens to contain such a path.
 */
export function isAuthenticatedTilePath(url: string): boolean {
  return URL.canParse(url, window.location.href) && isTilePath(new URL(url, window.location.href))
}

/**
 * MapLibre `transformRequest` callback: attaches the bearer token to requests
 * for tiles of the Skadia server and appends `v=<geodata version>` to those
 * made from geodata when the version is known.
 */
export function mapRequestTransform(url: string): RequestParameters {
  try {
    const resolved = new URL(url, window.location.href)
    if (isTilePath(resolved)) {
      let outUrl = url
      if (geodataVersion !== null && resolved.pathname.startsWith(GEODATA_TILE_PATH)) {
        resolved.searchParams.set(GEODATA_VERSION_PARAM, String(geodataVersion))
        outUrl = resolved.href
      }
      const token = getToken()
      if (token) {
        return { url: outUrl, headers: { Authorization: `Bearer ${token}` } }
      }
      return { url: outUrl }
    }
  } catch {
    // Malformed URL — pass through without credentials.
  }
  return { url }
}
