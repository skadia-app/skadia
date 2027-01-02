import { useEffect, useEffectEvent } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useHeatmapTiles } from '@/hooks/useHeatmapTiles'
import { updateHeatmapPaint } from '@/lib/mapHeatmap'
import { buildMapLineColor } from '@/lib/mapSportColors'
import { fetchTerraIncognita } from '@/api/terraIncognita'
import { removeTerraIncognitaLayers, addTerraIncognitaLayers } from '@/lib/mapTerraIncognita'
import type { MapFilterState, ViewMode } from '@/lib/mapFilterState'
import type { MapRef } from './mapRef'
import { useSharedHeatmap } from './useSharedHeatmap'
import { reconcileMapLayerOrder, type LayerOrderRef } from './mapLayerOrder'
import {
  activityOpacityScale,
  removeOverlayLayers,
  addActivityLayers,
  computeTracksOpacity,
  applyTrackHighlight,
} from './activityLayers'

interface ActivityLayerOptions {
  mapRef: MapRef
  styleVersion: number
  applyOrderRef?: LayerOrderRef
  currentUserId: string
  filters: MapFilterState
  viewMode: ViewMode
  /** Whether the heatmap shows what others may see. */
  shared?: boolean
  searching?: boolean
  highlightedTrackIds: readonly string[]
  globalSportColors: Record<string, string>
}

export function useActivityLayers({
  mapRef,
  styleVersion,
  applyOrderRef,
  currentUserId,
  filters,
  viewMode,
  shared = false,
  searching,
  highlightedTrackIds,
  globalSportColors,
}: ActivityLayerOptions) {
  const { tileUrl, teleportThresholdM, waiting, searchSettings } = useHeatmapTiles(
    currentUserId,
    viewMode === 'tracks' || viewMode === 'heatmap',
    filters,
    searching,
  )
  const { tileUrl: sharedTileUrl, notice: sharedNotice } = useSharedHeatmap({
    mapRef,
    styleVersion,
    userId: currentUserId,
    active: shared,
    filters,
    own: { teleportThresholdM, revision: searchSettings.revision, waiting },
  })
  const { data: terraIncognitaData, isFetching: terraIncognitaFetching } = useQuery({
    queryKey: ['terra-incognita'],
    queryFn: () => fetchTerraIncognita(),
    enabled: viewMode === 'terra_incognita',
    staleTime: Infinity, // server-side cache — no automatic refetch
  })

  // Late coverage responses should only rebuild the fog in discovery mode.
  const rings = viewMode === 'terra_incognita' ? terraIncognitaData?.rings : undefined
  // A new source needs the latest paint and highlight, but neither should replace it.
  const addLayers = useEffectEvent((map: NonNullable<MapRef['current']>, mode: 'tracks' | 'heatmap', url: string) => {
    addActivityLayers(map, { filters, viewMode: mode, tileUrl: url, globalSportColors, highlightedTrackIds })
  })

  useEffect(() => {
    const map = mapRef.current
    if (!map || !styleVersion) return
    removeOverlayLayers(map)
    removeTerraIncognitaLayers(map)
    // The address of the own tiles also changes when trips do, which then asks for the shared ones again.
    const shownUrl = shared ? sharedTileUrl : tileUrl
    if (viewMode === 'terra_incognita') {
      if (rings?.length) addTerraIncognitaLayers(map, rings)
    } else if (viewMode !== 'off' && shownUrl) {
      addLayers(map, viewMode, shownUrl)
    }
    if (applyOrderRef) reconcileMapLayerOrder(map, applyOrderRef.current)
  }, [mapRef, applyOrderRef, styleVersion, rings, viewMode, tileUrl, shared, sharedTileUrl])

  useEffect(() => {
    const map = mapRef.current
    if (!map || !styleVersion || viewMode !== 'heatmap') return
    updateHeatmapPaint(map, filters.heatmapColor, activityOpacityScale(filters.opacity))
  }, [mapRef, styleVersion, viewMode, filters.heatmapColor, filters.opacity])

  useEffect(() => {
    const map = mapRef.current
    if (!map || !styleVersion || viewMode !== 'tracks' || !map.getLayer('heatmap-lines')) return
    const color = buildMapLineColor(filters.colorConfig, globalSportColors)
    map.setPaintProperty('heatmap-lines', 'line-color', color)
    map.setPaintProperty('heatmap-track-highlight-line', 'line-color', color)
  }, [mapRef, styleVersion, viewMode, filters.colorConfig, globalSportColors])

  // Reactive highlight & dimming for Track Inspector
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0 || viewMode !== 'tracks') return

    // Zoom-only opacity and feature state avoid reparsing loaded tiles on highlight changes.
    const { lineOpacity, glowOpacity } = computeTracksOpacity(filters.opacity, highlightedTrackIds.length > 0)

    if (map.getLayer('heatmap-lines')) {
      map.setPaintProperty('heatmap-lines', 'line-opacity', lineOpacity)
    }
    if (map.getLayer('heatmap-tracks-glow')) {
      map.setPaintProperty('heatmap-tracks-glow', 'line-opacity', glowOpacity)
    }
    applyTrackHighlight(map, highlightedTrackIds)
  }, [mapRef, highlightedTrackIds, viewMode, filters.opacity, styleVersion])
  return {
    teleportThresholdM,
    searchSettings,
    waitingForTiles: waiting,
    sharedNotice,
    terraIncognitaData,
    terraIncognitaFetching,
  }
}
