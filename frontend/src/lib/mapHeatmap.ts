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

interface HeatmapLineStyle {
  width: number
  opacity: number
  blur: number
}

// Each ride adds its own line, so stacked rides add up. Zoomed out (`far`), the base line
// alone already shows a single ride, while the shade around it and the bright core grow
// slowly compared with it and only stand out on frequent routes. The inner shade is a bit
// stronger than in `near` because it is lighter and narrower there.
const HEATMAP_LAYERS: readonly { id: string; near: HeatmapLineStyle; far: HeatmapLineStyle }[] = [
  {
    id: 'heatmap-glow-outer',
    near: { width: 16, opacity: 0.1, blur: 8 },
    far: { width: 13, opacity: 0.08, blur: 6 },
  },
  {
    id: 'heatmap-glow-mid',
    near: { width: 9, opacity: 0.15, blur: 4 },
    far: { width: 7, opacity: 0.18, blur: 3 },
  },
  {
    id: 'heatmap-base',
    near: { width: 4, opacity: 0.28, blur: 0 },
    far: { width: 3.2, opacity: 0.42, blur: 0 },
  },
  {
    id: 'heatmap-bright',
    near: { width: 2, opacity: 0.2, blur: 0 },
    far: { width: 2.4, opacity: 0.12, blur: 0 },
  },
  {
    id: 'heatmap-hot',
    near: { width: 1, opacity: 0.12, blur: 0 },
    far: { width: 1.6, opacity: 0.1, blur: 0 },
  },
]
// Up to the first zoom the far style applies, from the second on the near style. Further
// out, the far style gets thinner and more opaque, see `heatmapStyleCurve`.
const HEATMAP_FAR_ZOOM = 12
const HEATMAP_NEAR_ZOOM = 14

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

type HeatmapGlowColors = [string, string, string, string, string]

/**
 * Derives the five glow levels for heatmap mode from a hex color. Zoomed out, the shade
 * keeps more of the color, so that it reads as part of the line and not as a black border.
 */
function deriveHeatmapGlowColors(hex: string): { near: HeatmapGlowColors; far: HeatmapGlowColors } {
  const r = parseInt(hex.slice(1, 3), 16)
  const g = parseInt(hex.slice(3, 5), 16)
  const b = parseInt(hex.slice(5, 7), 16)
  const toHex = (n: number) =>
    Math.round(Math.max(0, Math.min(255, n)))
      .toString(16)
      .padStart(2, '0')
  const rgb = (rr: number, gg: number, bb: number) => `#${toHex(rr)}${toHex(gg)}${toHex(bb)}`
  const shade = (factor: number) => rgb(r * factor, g * factor, b * factor)
  const bright = rgb(r + (255 - r) * 0.35, g + (255 - g) * 0.25, b * 0.6)
  const hot = rgb(r + (255 - r) * 0.7, g + (255 - g) * 0.7, b + (255 - b) * 0.5)
  return {
    near: [shade(0.15), shade(0.35), hex, bright, hot],
    far: [shade(0.25), shade(0.55), hex, bright, hot],
  }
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

// Joined lines look wider and softer at low zooms, so all lines get thinner and more
// opaque down to LOW_ZOOM.
const LOW_ZOOM = 8
const LOW_SIZE_FACTOR = 0.75
const LOW_OPACITY_FACTOR = 1.3

function heatmapZoomCurve(low: number, high: number): ExpressionSpecification {
  return ['interpolate', ['linear'], ['zoom'], LOW_ZOOM, low, 11, high]
}

export function heatmapLineSize(pixels: number): ExpressionSpecification {
  return heatmapZoomCurve(pixels * LOW_SIZE_FACTOR, pixels)
}

export function heatmapLineOpacity(opacity: number): ExpressionSpecification {
  return heatmapZoomCurve(Math.min(1, opacity * LOW_OPACITY_FACTOR), Math.min(1, opacity))
}

function heatmapStyleCurve(far: number, near: number, lowFactor: number): ExpressionSpecification {
  return [
    'interpolate',
    ['linear'],
    ['zoom'],
    LOW_ZOOM,
    far * lowFactor,
    HEATMAP_FAR_ZOOM,
    far,
    HEATMAP_NEAR_ZOOM,
    near,
  ]
}

function heatmapColorCurve(far: string, near: string): string | ExpressionSpecification {
  if (far === near) return near
  return ['interpolate', ['linear'], ['zoom'], HEATMAP_FAR_ZOOM, far, HEATMAP_NEAR_ZOOM, near]
}

function heatmapStyles(colorHex: string, opacityScale: number) {
  const colors = deriveHeatmapGlowColors(colorHex)
  return HEATMAP_LAYERS.map(({ id, near, far }, index) => ({
    id,
    color: heatmapColorCurve(colors.far[index], colors.near[index]),
    width: heatmapStyleCurve(far.width, near.width, LOW_SIZE_FACTOR),
    blur: heatmapStyleCurve(far.blur, near.blur, LOW_SIZE_FACTOR),
    opacity: heatmapStyleCurve(far.opacity * opacityScale, near.opacity * opacityScale, LOW_OPACITY_FACTOR),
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
          'line-width': l.width,
          'line-opacity': l.opacity,
          'line-blur': l.blur,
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
