import type * as maplibregl from '@/lib/maplibre'
import { getAllSportKeys } from '@/lib/sportOptions'
import { buildMapLineColor } from '@/lib/mapSportColors'
import { opacityPercentToFloat } from '@/lib/mapStyles'
import { getTileBaseUrl } from '@/lib/mapRequestTransform'
import { HEATMAP_SOURCE_ID, addHeatmapLayers as addHeatmapGlowLayers, removeHeatmapLayers } from '@/lib/mapHeatmap'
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

  // Cache buster: forces fresh tiles after MVT function changes.
  // Bump after every heatmap_lines_mvt / heatmap_points_mvt migration.
  params.set('_v', '000387-1')

  return `${base}?${params}`
}
const TRACKS_LAYER_IDS = [
  'heatmap-tracks-glow',
  'heatmap-lines',
  'heatmap-track-highlight-halo',
  'heatmap-track-highlight-line',
] as const

export function trackHighlightFilter(trackIds: readonly string[]): maplibregl.FilterSpecification {
  return ['in', ['get', 'activity_id'], ['literal', [...trackIds]]]
}

export function computeTracksOpacity(
  opacityPercent: number,
  dimmed: boolean,
): { lineOpacity: number; glowOpacity: number } {
  const baseOpacity = Math.pow(opacityPercentToFloat(opacityPercent), 2)
  const lineOpacity =
    dimmed && baseOpacity > 0
      ? baseOpacity <= 0.08
        ? baseOpacity * 0.22
        : Math.max(0.08, baseOpacity * 0.22)
      : baseOpacity
  return {
    lineOpacity,
    glowOpacity: lineOpacity * 0.35,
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
      maxzoom: 14,
    })

    const lineColor = buildMapLineColor(filters.colorConfig, globalSportColors)
    const { lineOpacity, glowOpacity } = computeTracksOpacity(filters.opacity, highlightedTrackIds.length > 0)
    const highlightFilter = trackHighlightFilter(highlightedTrackIds)

    // Subtle glow layer below the actual tracks
    map.addLayer({
      id: 'heatmap-tracks-glow',
      type: 'line',
      source: HEATMAP_SOURCE_ID,
      'source-layer': 'heatmap_lines',
      paint: {
        'line-color': '#F97316',
        'line-width': 5,
        'line-opacity': glowOpacity,
        'line-blur': 2,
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
        'line-width': 2,
        'line-opacity': lineOpacity,
      },
    })

    // Crisp white halo underneath the highlighted track
    map.addLayer({
      id: 'heatmap-track-highlight-halo',
      type: 'line',
      source: HEATMAP_SOURCE_ID,
      'source-layer': 'heatmap_lines',
      filter: highlightFilter,
      layout: {
        'line-cap': 'round',
        'line-join': 'round',
      },
      paint: {
        'line-color': '#FFFFFF',
        'line-width': 8,
        'line-blur': 2,
        'line-opacity': 0.9,
      },
    })

    // Full-opacity highlighted track line above all other tracks
    map.addLayer({
      id: 'heatmap-track-highlight-line',
      type: 'line',
      source: HEATMAP_SOURCE_ID,
      'source-layer': 'heatmap_lines',
      filter: highlightFilter,
      layout: {
        'line-cap': 'round',
        'line-join': 'round',
      },
      paint: {
        'line-color': lineColor,
        'line-width': 4,
        'line-opacity': 1,
      },
    })
  } else {
    // Heatmap: 5 stacked glow layers — alpha compositing creates natural
    // brightness differences: heavily used routes glow brighter/warmer.
    addHeatmapGlowLayers(
      map,
      tileUrl,
      filters.heatmapColor,
      undefined,
      Math.pow(opacityPercentToFloat(filters.opacity), 2),
    )
  }
}
