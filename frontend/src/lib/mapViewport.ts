// Position and settings of the main map, kept in the browser between visits.
import type { ViewMode } from '@/lib/mapFilterState'
import type { BaseStyle } from '@/lib/mapStyles'

const VIEWPORT_KEY = 'skadia-map-viewport'

export interface StoredViewport {
  center: [number, number]
  zoom: number
  viewMode: ViewMode
  baseStyle: BaseStyle
}

/** Shown before the main map was opened for the first time. */
export const INITIAL_MAP_CENTER: [number, number] = [10.45, 51.16]
export const INITIAL_MAP_ZOOM = 6

function hasPosition(stored: Partial<StoredViewport> | null): stored is StoredViewport {
  const { center, zoom } = stored ?? {}
  return Array.isArray(center) && center.length === 2 && [...center, zoom].every(Number.isFinite)
}

/** The stored viewport, or null when there is none with a usable position. */
export function loadViewport(): StoredViewport | null {
  try {
    const stored = JSON.parse(localStorage.getItem(VIEWPORT_KEY) ?? 'null')
    return hasPosition(stored) ? stored : null
  } catch {
    return null
  }
}

export function saveViewport(v: StoredViewport) {
  try {
    localStorage.setItem(VIEWPORT_KEY, JSON.stringify(v))
  } catch {
    /* ignore */
  }
}
