import type { RequestParameters } from 'maplibre-gl'
import { getToken } from '@/lib/auth'

const TILE_PROXY_PATH_PREFIX = '/api/v1/tiles/'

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

export function getGeodataVersion(): number | null {
  return geodataVersion
}

/**
 * Returns the absolute base URL of the authenticated tile proxy on the current
 * origin. MapLibre tile workers and TileJSON rewriting require absolute URLs.
 */
export function getTileBaseUrl(): string {
  return `${window.location.origin}/api/v1/tiles`
}

/**
 * MapLibre `transformRequest` callback for same-origin tile proxy requests
 * (`/api/v1/tiles/...`): attaches the bearer token and appends
 * `v=<geodata version>` when the version is known.
 *
 * Restricting to `window.location.origin` ensures user credentials are never
 * leaked to third-party map layer hosts whose URLs happen to contain
 * `/api/v1/tiles/`.
 */
export function mapRequestTransform(url: string): RequestParameters {
  try {
    const resolved = new URL(url, window.location.href)
    if (resolved.origin === window.location.origin && resolved.pathname.startsWith(TILE_PROXY_PATH_PREFIX)) {
      let outUrl = url
      if (geodataVersion !== null) {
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
