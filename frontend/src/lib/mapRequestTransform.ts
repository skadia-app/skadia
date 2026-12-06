import type { RequestParameters } from 'maplibre-gl'
import { getToken } from '@/lib/auth'

const TILE_PROXY_PATH_PREFIX = '/api/v1/tiles/'

/**
 * Returns the absolute base URL of the authenticated tile proxy on the current
 * origin. MapLibre tile workers and TileJSON rewriting require absolute URLs.
 */
export function getTileBaseUrl(): string {
  return `${window.location.origin}/api/v1/tiles`
}

/**
 * MapLibre `transformRequest` callback that attaches the bearer token only for
 * same-origin tile proxy requests (`/api/v1/tiles/...`).
 *
 * Restricting to `window.location.origin` ensures user credentials are never
 * leaked to third-party map layer hosts whose URLs happen to contain
 * `/api/v1/tiles/`.
 */
export function mapRequestTransform(url: string): RequestParameters {
  try {
    const resolved = new URL(url, window.location.href)
    if (resolved.origin === window.location.origin && resolved.pathname.startsWith(TILE_PROXY_PATH_PREFIX)) {
      const token = getToken()
      if (token) {
        return { url, headers: { Authorization: `Bearer ${token}` } }
      }
    }
  } catch {
    // Malformed URL — pass through without credentials.
  }
  return { url }
}
