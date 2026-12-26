import type * as maplibregl from '@/lib/maplibre'
import { getAllSportKeys } from '@/lib/sportOptions'
import { buildMapLineColor } from '@/lib/mapSportColors'
import { opacityPercentToFloat } from '@/lib/mapStyles'
import { getTileBaseUrl } from '@/lib/mapRequestTransform'
import {
  HEATMAP_MAX_ZOOM,
  HEATMAP_SOURCE_ID,
  HEATMAP_TILE_VERSION,
  addHeatmapLayers as addHeatmapGlowLayers,
  heatmapLineOpacity,
  heatmapLineSize,
  removeHeatmapLayers,
} from '@/lib/mapHeatmap'
import { applyMapModifierParams } from '@/lib/mapFilterUrl'
import type { MapFilterState } from '@/lib/mapFilterState'

const ALL_SPORT_KEYS = getAllSportKeys()
function buildTileUrl(
  filters: MapFilterState,
  teleportThresholdM: number, // 0 = no filter
  samplingIntervalM: number,
  userId: string, // privacy: filter by current user
): string {
  // Tile workers require an absolute URL.
  const base = `${getTileBaseUrl()}/heatmap_lines/{z}/{x}/{y}`
  const params = new URLSearchParams()

  params.set('user_id', userId)

  const allSelected = filters.sportTypes === null || filters.sportTypes.size === ALL_SPORT_KEYS.length
  if (!allSelected && filters.sportTypes !== null && filters.sportTypes.size > 0) {
    params.set('sport_type', Array.from(filters.sportTypes).join(','))
  }
  if (filters.dateFrom) params.set('date_from', filters.dateFrom)
  if (filters.dateTo) params.set('date_to', filters.dateTo)
  if (teleportThresholdM > 0) {
    params.set('teleport_threshold_m', String(teleportThresholdM))
  }
  if (samplingIntervalM > 0) {
    params.set('sample_interval_m', String(samplingIntervalM))
  }
  const effectiveIncludeTags = new Set((filters.tagFilters ?? []).filter(f => f.state === 'include').map(f => f.id))
  const effectiveExcludeTags = new Set((filters.tagFilters ?? []).filter(f => f.state === 'exclude').map(f => f.id))
  applyMapModifierParams(params, filters)
  const includeGear = (filters.gearFilters ?? []).filter(f => f.state === 'include').map(f => f.id)
  const excludeGear = (filters.gearFilters ?? []).filter(f => f.state === 'exclude').map(f => f.id)
  if (effectiveIncludeTags.size) params.set('include_tags', Array.from(effectiveIncludeTags).join(','))
  if (effectiveExcludeTags.size) params.set('exclude_tags', Array.from(effectiveExcludeTags).join(','))
  if (includeGear.length) params.set('include_gear', includeGear.join(','))
  if (excludeGear.length) params.set('exclude_gear', excludeGear.join(','))
  if (filters.countryCodes.length) params.set('country_codes', filters.countryCodes.join(','))

  params.set('_v', HEATMAP_TILE_VERSION)

  return `${base}?${params}`
}
const TRACKS_LAYER_IDS = [
  'heatmap-tracks-glow',
  'heatmap-lines',
  'heatmap-track-highlight-halo',
  'heatmap-track-highlight-line',
] as const

const TRACK_FEATURES = { source: HEATMAP_SOURCE_ID, sourceLayer: 'heatmap_lines' } as const
const IS_HIGHLIGHTED: maplibregl.ExpressionSpecification = ['boolean', ['feature-state', 'highlighted'], false]
// Highlighted ids per tracks source; a rebuilt source starts empty.
const appliedTrackHighlights = new WeakMap<object, ReadonlySet<string>>()

/**
 * Marks the given activities as highlighted. Uses feature state instead of a
 * layer filter: a filter change makes MapLibre parse every loaded tile again,
 * and quick changes (hovering down a list) then queue up for seconds.
 * Only the difference to the last call is sent: removing the states of the
 * whole source layer and setting the new ones would keep ids set earlier in
 * the same frame.
 */
export function applyTrackHighlight(map: maplibregl.Map, trackIds: readonly string[]) {
  const source = map.getSource(HEATMAP_SOURCE_ID)
  if (!source) return
  const previous = appliedTrackHighlights.get(source) ?? new Set<string>()
  const next = new Set(trackIds)
  for (const id of previous) {
    if (!next.has(id)) map.removeFeatureState({ ...TRACK_FEATURES, id })
  }
  for (const id of next) {
    if (!previous.has(id)) map.setFeatureState({ ...TRACK_FEATURES, id }, { highlighted: true })
  }
  appliedTrackHighlights.set(source, next)
}

function activityOpacityScale(opacityPercent: number) {
  return Math.pow(opacityPercentToFloat(opacityPercent), 2)
}

export function computeTracksOpacity(opacityPercent: number, dimmed: boolean) {
  const baseOpacity = activityOpacityScale(opacityPercent)
  const lineOpacity =
    dimmed && baseOpacity > 0
      ? baseOpacity <= 0.08
        ? baseOpacity * 0.22
        : Math.max(0.08, baseOpacity * 0.22)
      : baseOpacity
  return {
    lineOpacity: heatmapLineOpacity(lineOpacity),
    glowOpacity: heatmapLineOpacity(lineOpacity * 0.35),
  }
}

export function removeOverlayLayers(map: maplibregl.Map) {
  for (const id of TRACKS_LAYER_IDS) {
    if (map.getLayer(id)) map.removeLayer(id)
  }
  removeHeatmapLayers(map)
}

export function addActivityLayers(
  map: maplibregl.Map,
  {
    filters,
    viewMode,
    teleportThresholdM,
    samplingIntervalM,
    userId,
    globalSportColors,
    highlightedTrackIds,
  }: {
    filters: MapFilterState
    viewMode: 'tracks' | 'heatmap'
    teleportThresholdM: number
    samplingIntervalM: number
    userId: string
    globalSportColors: Record<string, string>
    highlightedTrackIds: readonly string[]
  },
) {
  if (!userId || filters.sportTypes?.size === 0) return
  const tileUrl = buildTileUrl(filters, teleportThresholdM, samplingIntervalM, userId)

  if (viewMode === 'tracks') {
    map.addSource(HEATMAP_SOURCE_ID, {
      type: 'vector',
      tiles: [tileUrl],
      minzoom: 0,
      maxzoom: HEATMAP_MAX_ZOOM,
      promoteId: { heatmap_lines: 'activity_id' },
    })

    const lineColor = buildMapLineColor(filters.colorConfig, globalSportColors)
    const { lineOpacity, glowOpacity } = computeTracksOpacity(filters.opacity, highlightedTrackIds.length > 0)

    // No layer sets a layout, so all four share one bucket per tile.
    // Round caps would extend the lines into privacy gaps.

    // Subtle glow layer below the actual tracks
    map.addLayer({
      id: 'heatmap-tracks-glow',
      type: 'line',
      source: HEATMAP_SOURCE_ID,
      'source-layer': 'heatmap_lines',
      paint: {
        'line-color': '#F97316',
        'line-width': heatmapLineSize(5),
        'line-opacity': glowOpacity,
        'line-blur': heatmapLineSize(2),
      },
    })

    // Actual track lines with user-defined color
    map.addLayer({
      id: 'heatmap-lines',
      type: 'line',
      source: HEATMAP_SOURCE_ID,
      'source-layer': 'heatmap_lines',
      paint: {
        'line-color': lineColor,
        'line-width': heatmapLineSize(2),
        'line-opacity': lineOpacity,
      },
    })

    // Crisp white halo underneath the highlighted track
    map.addLayer({
      id: 'heatmap-track-highlight-halo',
      type: 'line',
      source: HEATMAP_SOURCE_ID,
      'source-layer': 'heatmap_lines',
      paint: {
        'line-color': '#FFFFFF',
        'line-width': ['case', IS_HIGHLIGHTED, 8, 0],
        'line-blur': 2,
        'line-opacity': ['case', IS_HIGHLIGHTED, 0.9, 0],
      },
    })

    // Full-opacity highlighted track line above all other tracks
    map.addLayer({
      id: 'heatmap-track-highlight-line',
      type: 'line',
      source: HEATMAP_SOURCE_ID,
      'source-layer': 'heatmap_lines',
      paint: {
        'line-color': lineColor,
        'line-width': ['case', IS_HIGHLIGHTED, 4, 0],
        'line-opacity': ['case', IS_HIGHLIGHTED, 1, 0],
      },
    })
    applyTrackHighlight(map, highlightedTrackIds)
  } else {
    // Heatmap: 5 stacked glow layers — alpha compositing creates natural
    // brightness differences: heavily used routes glow brighter/warmer.
    addHeatmapGlowLayers(map, tileUrl, filters.heatmapColor, undefined, activityOpacityScale(filters.opacity))
  }
}
