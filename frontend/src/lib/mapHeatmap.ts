import type { ExpressionSpecification, Map as MaplibreMap } from 'maplibre-gl'
import { applyMapModifierParams } from '@/lib/mapFilterUrl'
import type { MapFilterState } from '@/lib/mapFilterState'
import { getAllSportKeys } from '@/lib/sportOptions'
import { getTileBaseUrl } from '@/lib/mapRequestTransform'

export const HEATMAP_SOURCE_ID = 'heatmap'
export const HEATMAP_MAX_ZOOM = 16
export const HEATMAP_MAX_GAP_M = 2000
// Bump with every change of the tile function or of all stored lines, or browsers can
// show old tiles for up to an hour.
const HEATMAP_TILE_VERSION = '4'

const HEATMAP_LAYERS = [
  { id: 'heatmap-glow-outer', width: 16, opacity: 0.1, blur: 8 },
  { id: 'heatmap-glow-mid', width: 9, opacity: 0.15, blur: 4 },
  { id: 'heatmap-base', width: 4, opacity: 0.28, blur: 0 },
  { id: 'heatmap-bright', width: 2, opacity: 0.2, blur: 0 },
  { id: 'heatmap-hot', width: 1, opacity: 0.12, blur: 0 },
] as const

export const DEFAULT_HEATMAP_COLOR = '#F97316'

/** Reads the persisted heatmap color from localStorage using the same key as MapPage. */
export function loadHeatmapColor(): string {
  try {
    const saved = localStorage.getItem('skadia-sport-colors')
    if (saved) {
      const parsed = JSON.parse(saved) as Record<string, unknown>
      if (typeof parsed.heatmapColor === 'string') return parsed.heatmapColor
    }
  } catch {
    /* ignore */
  }
  return DEFAULT_HEATMAP_COLOR
}

/** Persists the heatmap color using the same localStorage key as MapPage. */
export function saveHeatmapColor(hex: string): void {
  try {
    const saved = localStorage.getItem('skadia-sport-colors')
    const existing = saved ? (JSON.parse(saved) as Record<string, unknown>) : {}
    localStorage.setItem('skadia-sport-colors', JSON.stringify({ ...existing, heatmapColor: hex }))
  } catch {
    /* ignore */
  }
}

/** Derives the five glow levels for heatmap mode from a hex color. */
export function deriveHeatmapGlowColors(hex: string): [string, string, string, string, string] {
  const r = parseInt(hex.slice(1, 3), 16)
  const g = parseInt(hex.slice(3, 5), 16)
  const b = parseInt(hex.slice(5, 7), 16)
  const toHex = (n: number) =>
    Math.round(Math.max(0, Math.min(255, n)))
      .toString(16)
      .padStart(2, '0')
  const rgb = (rr: number, gg: number, bb: number) => `#${toHex(rr)}${toHex(gg)}${toHex(bb)}`
  return [
    rgb(r * 0.15, g * 0.15, b * 0.15),
    rgb(r * 0.35, g * 0.35, b * 0.35),
    hex,
    rgb(r + (255 - r) * 0.35, g + (255 - g) * 0.25, b * 0.6),
    rgb(r + (255 - r) * 0.7, g + (255 - g) * 0.7, b + (255 - b) * 0.5),
  ]
}

const ALL_SPORT_KEYS = getAllSportKeys()

// Sorted, so the same selection in another order keeps the address.
function joinSorted(values: Iterable<string>) {
  return Array.from(values).sort().join(',')
}

function applyIdFilters(
  params: URLSearchParams,
  type: 'gear' | 'tags',
  filters: MapFilterState['gearFilters'] | MapFilterState['tagFilters'],
) {
  for (const state of ['include', 'exclude']) {
    const ids = new Set(filters.filter(filter => filter.state === state).map(filter => filter.id))
    if (ids.size) params.set(`${state}_${type}`, joinSorted(ids))
  }
}

/** Data predicates only. An absent sport key means all sports, an empty value means none. */
export function heatmapFilterParams(filters?: MapFilterState, teleportThresholdM = 0) {
  const params = new URLSearchParams()
  if (teleportThresholdM > 0 && teleportThresholdM < HEATMAP_MAX_GAP_M) {
    params.set('teleport_threshold_m', String(teleportThresholdM))
  }
  if (!filters) return params
  const allSelected =
    filters.sportTypes === null ||
    (filters.sportTypes.size === ALL_SPORT_KEYS.length && ALL_SPORT_KEYS.every(key => filters.sportTypes?.has(key)))
  if (!allSelected && filters.sportTypes !== null) {
    params.set('sport_type', joinSorted(filters.sportTypes))
  }
  if (filters.dateFrom) params.set('date_from', filters.dateFrom)
  if (filters.dateTo) params.set('date_to', filters.dateTo)
  applyMapModifierParams(params, filters)
  applyIdFilters(params, 'tags', filters.tagFilters ?? [])
  applyIdFilters(params, 'gear', filters.gearFilters ?? [])
  if (filters.countryCodes.length) params.set('country_codes', joinSorted(filters.countryCodes))
  return params
}

export function buildHeatmapTileUrl(
  userID: string,
  teleportThresholdM = 0,
  filters?: MapFilterState,
  revision = 0,
): string {
  const version = revision ? `${HEATMAP_TILE_VERSION}.${revision}` : HEATMAP_TILE_VERSION
  const params = new URLSearchParams({ user_id: userID, _v: version })
  for (const [key, value] of heatmapFilterParams(filters, teleportThresholdM)) params.set(key, value)
  return `${getTileBaseUrl()}/heatmap_lines/{z}/{x}/{y}?${params}`
}

// Joined lines look wider and softer at low zooms.
function heatmapZoomCurve(low: number, high: number): ExpressionSpecification {
  return ['interpolate', ['linear'], ['zoom'], 8, low, 11, high]
}

export function heatmapLineSize(pixels: number): ExpressionSpecification {
  return heatmapZoomCurve(pixels * 0.75, pixels)
}

export function heatmapLineOpacity(opacity: number): ExpressionSpecification {
  return heatmapZoomCurve(Math.min(1, opacity * 1.3), Math.min(1, opacity))
}

function heatmapStyles(colorHex: string, opacityScale: number) {
  const colors = deriveHeatmapGlowColors(colorHex)
  return HEATMAP_LAYERS.map((layer, index) => ({
    ...layer,
    color: colors[index],
    opacity: heatmapLineOpacity(layer.opacity * opacityScale),
  }))
}

export function updateHeatmapPaint(map: MaplibreMap, colorHex: string, opacityScale = 1) {
  for (const layer of heatmapStyles(colorHex, opacityScale)) {
    if (!map.getLayer(layer.id)) continue
    map.setPaintProperty(layer.id, 'line-color', layer.color)
    map.setPaintProperty(layer.id, 'line-opacity', layer.opacity)
  }
}

/**
 * Adds the five heatmap glow layers to the map.
 * @param beforeLayerId Layer ID inserted before the heatmap so the heatmap stays below it.
 */
export function addHeatmapLayers(
  map: MaplibreMap,
  tileUrl: string,
  colorHex: string,
  beforeLayerId?: string,
  opacityScale = 1.0,
): void {
  if (map.getSource(HEATMAP_SOURCE_ID)) return // already present

  // Only use beforeLayerId if the layer actually exists (avoids MapLibre error
  // when heatmap effect runs before track layers are added after style change)
  const safeBeforeId = beforeLayerId && map.getLayer(beforeLayerId) ? beforeLayerId : undefined

  map.addSource(HEATMAP_SOURCE_ID, {
    type: 'vector',
    tiles: [tileUrl],
    minzoom: 0,
    maxzoom: HEATMAP_MAX_ZOOM,
  })

  for (const l of heatmapStyles(colorHex, opacityScale)) {
    map.addLayer(
      {
        id: l.id,
        type: 'line',
        source: HEATMAP_SOURCE_ID,
        'source-layer': 'heatmap_lines',
        paint: {
          'line-color': l.color,
          'line-width': heatmapLineSize(l.width),
          'line-opacity': l.opacity,
          'line-blur': l.blur ? heatmapLineSize(l.blur) : 0,
        },
      },
      safeBeforeId,
    )
  }
}

/** Removes all heatmap layers and the heatmap source from the map. */
export function removeHeatmapLayers(map: MaplibreMap): void {
  for (const { id } of HEATMAP_LAYERS) {
    if (map.getLayer(id)) map.removeLayer(id)
  }
  if (map.getSource(HEATMAP_SOURCE_ID)) map.removeSource(HEATMAP_SOURCE_ID)
}
