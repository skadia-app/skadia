import { useEffect } from 'react'
import { useQuery } from '@tanstack/react-query'
import type * as maplibregl from '@/lib/maplibre'
import { buildMapLineColor } from '@/lib/mapSportColors'
import { getHeatmapSettings } from '@/api/settings'
import { fetchTerraIncognita } from '@/api/terraIncognita'
import { removeTerraIncognitaLayers, addTerraIncognitaLayers } from '@/lib/mapTerraIncognita'
import type { MapFilterState, ViewMode } from '@/lib/mapFilterState'
import type { MapRef } from './mapRef'
import { reconcileMapLayerOrder, type LayerOrderRef } from './mapLayerOrder'
import { removeOverlayLayers, addActivityLayers, computeTracksOpacity } from './activityLayers'

interface ActivityLayerOptions {
  mapRef: MapRef
  styleVersion: number
  applyOrderRef: LayerOrderRef
  currentUserId: string
  filters: MapFilterState
  viewMode: ViewMode
  highlightedActivityId: string | null
  globalSportColors: Record<string, string>
}

export function useActivityLayers({
  mapRef,
  styleVersion,
  applyOrderRef,
  currentUserId,
  filters,
  viewMode,
  highlightedActivityId,
  globalSportColors,
}: ActivityLayerOptions) {
  // Load heatmap settings (teleport filter)
  const { data: heatmapSettings } = useQuery({
    queryKey: ['heatmap-settings'],
    queryFn: getHeatmapSettings,
  })
  const teleportThresholdM = heatmapSettings?.teleport_filter_map ? (heatmapSettings.teleport_threshold_m ?? 2000) : 0

  const samplingIntervalM = heatmapSettings?.sampling_interval_m ?? 20
  const { data: terraIncognitaData, isFetching: terraIncognitaFetching } = useQuery({
    queryKey: ['terra-incognita'],
    queryFn: () => fetchTerraIncognita(),
    staleTime: Infinity, // server-side cache — no automatic refetch
  })

  // Late coverage responses should only rebuild the fog in discovery mode.
  const rings = viewMode === 'terra_incognita' ? terraIncognitaData?.rings : undefined
  // Only this effect creates activity sources. Changing the highlighted track
  // or toggling location pins must not discard already loaded tiles.
  useEffect(() => {
    const map = mapRef.current
    if (!map || !styleVersion) return
    removeOverlayLayers(map)
    removeTerraIncognitaLayers(map)
    if (viewMode === 'terra_incognita') {
      if (rings?.length) addTerraIncognitaLayers(map, rings)
    } else if (viewMode !== 'off') {
      addActivityLayers(map, {
        filters,
        viewMode,
        teleportThresholdM,
        samplingIntervalM,
        userId: currentUserId,
        globalSportColors,
        highlightedActivityId,
      })
    }

    reconcileMapLayerOrder(map, applyOrderRef.current)
  }, [
    mapRef,
    applyOrderRef,
    rings,
    filters.sportTypes,
    filters.dateFrom,
    filters.dateTo,
    filters.opacity,
    filters.colorConfig,
    filters.heatmapColor,
    filters.tagFilters,
    filters.gearFilters,
    filters.countryCodes,
    filters.isElectric,
    filters.isCommute,
    viewMode,
    heatmapSettings,
    teleportThresholdM,
    samplingIntervalM,
    styleVersion,
    currentUserId,
    globalSportColors,
  ])
  // Reactive highlight & dimming for Track Inspector
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0 || viewMode !== 'tracks') return

    const { lineOpacity, glowOpacity } = computeTracksOpacity(filters.opacity, Boolean(highlightedActivityId))
    const filterExpr: maplibregl.FilterSpecification = ['==', ['get', 'activity_id'], highlightedActivityId ?? '']
    const lineColor = buildMapLineColor(filters.colorConfig, globalSportColors)

    if (map.getLayer('heatmap-lines')) {
      map.setPaintProperty('heatmap-lines', 'line-opacity', lineOpacity)
    }
    if (map.getLayer('heatmap-tracks-glow')) {
      map.setPaintProperty('heatmap-tracks-glow', 'line-opacity', glowOpacity)
    }
    if (map.getLayer('heatmap-track-highlight-halo')) {
      map.setFilter('heatmap-track-highlight-halo', filterExpr)
    }
    if (map.getLayer('heatmap-track-highlight-line')) {
      map.setFilter('heatmap-track-highlight-line', filterExpr)
      map.setPaintProperty('heatmap-track-highlight-line', 'line-color', lineColor)
    }
  }, [
    highlightedActivityId,
    viewMode,
    filters.opacity,
    filters.colorConfig,
    globalSportColors,
    heatmapSettings,
    styleVersion,
  ])
  return { teleportThresholdM, terraIncognitaData, terraIncognitaFetching }
}
