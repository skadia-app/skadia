import type { MapLayer } from '@/api/mapLayers'

export const MAP_DEFAULTS_STORAGE_KEY = 'skadia-map-defaults'
export const FALLBACK_DEFAULT_BASE_STYLE = 'osm'

/**
 * Reads the user's persisted default base layer key from `skadia-map-defaults`.
 * Returns `'osm'` if unset or malformed.
 */
export function loadDefaultBaseStyle(): string {
  try {
    const raw = localStorage.getItem(MAP_DEFAULTS_STORAGE_KEY)
    if (raw) {
      const parsed = JSON.parse(raw) as { defaultBaseStyle?: unknown }
      if (typeof parsed.defaultBaseStyle === 'string' && parsed.defaultBaseStyle.trim() !== '') {
        return parsed.defaultBaseStyle
      }
    }
  } catch {
    // Ignore storage or JSON errors and use the fallback key.
  }
  return FALLBACK_DEFAULT_BASE_STYLE
}

/**
 * Persists the user's chosen default base layer key into `skadia-map-defaults`,
 * preserving any other stored keys.
 */
export function saveDefaultBaseStyle(key: string): void {
  try {
    const raw = localStorage.getItem(MAP_DEFAULTS_STORAGE_KEY)
    let existing: Record<string, unknown> = {}
    if (raw) {
      try {
        const parsed: unknown = JSON.parse(raw)
        if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
          existing = parsed as Record<string, unknown>
        }
      } catch {
        // Malformed JSON — replace with a clean object on save.
      }
    }
    localStorage.setItem(MAP_DEFAULTS_STORAGE_KEY, JSON.stringify({ ...existing, defaultBaseStyle: key }))
  } catch {
    // Ignore storage errors (private mode / quota).
  }
}

/** Selects a requested base map, or the first available one, without changing the saved choice. */
export function resolveBaseMapLayer(layers: readonly MapLayer[], requestedKey: string): MapLayer | null {
  return layers.find(layer => layer.key === requestedKey) ?? layers[0] ?? null
}
