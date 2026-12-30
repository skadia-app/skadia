import { useEffect, useEffectEvent, type RefObject } from 'react'
import { queryOptions, useQuery } from '@tanstack/react-query'
import type { Map as MaplibreMap } from 'maplibre-gl'
import { getHeatmapSettings } from '@/api/settings'
import { useHeatmapRevision } from '@/lib/heatmapRevision'
import type { MapFilterState } from '@/lib/mapFilterState'
import {
  HEATMAP_MAX_GAP_M,
  addHeatmapLayers,
  buildHeatmapTileUrl,
  loadHeatmapColor,
  removeHeatmapLayers,
  updateHeatmapPaint,
} from '@/lib/mapHeatmap'

/** The one query for these settings: the settings page and the activity view share its cache entry. */
export const heatmapSettingsQuery = queryOptions({
  queryKey: ['heatmap-settings'],
  queryFn: () => getHeatmapSettings(),
  // Maps wait for the first answer, so a retry should not take the usual second.
  retryDelay: 250,
})

export function useHeatmapTiles(userId: string, enabled: boolean, filters?: MapFilterState, searching = false) {
  const active = enabled && !!userId && filters?.sportTypes?.size !== 0
  // The area reader needs the same split distance and revision even when
  // no line source is being displayed. Never enable tiles just for a search.
  const reading = active || (searching && !!userId)
  const { data, isFetched, isError, fetchStatus, refetch } = useQuery({ ...heatmapSettingsQuery, enabled: reading })
  // isFetched stays true during later attempts, including after the first error.
  const teleportThresholdM = data?.teleport_filter_map ? (data.teleport_threshold_m ?? HEATMAP_MAX_GAP_M) : 0
  const revision = useHeatmapRevision(reading ? userId : '')
  const tileUrl = active && isFetched ? buildHeatmapTileUrl(userId, teleportThresholdM, filters, revision) : null
  return {
    tileUrl,
    teleportThresholdM,
    waiting: active && !isFetched,
    searchSettings: { revision, data, pending: !isFetched || fetchStatus !== 'idle', failed: isError, refetch },
  }
}

interface HeatmapOverlayOptions {
  mapRef: RefObject<MaplibreMap | null>
  styleVersion: number
  ready?: boolean
  userId: string
  enabled: boolean
  before: string | readonly string[]
  color?: string
}

/** A heatmap below the track or objects being edited. */
export function useHeatmapOverlay({
  mapRef,
  styleVersion,
  ready = styleVersion > 0,
  userId,
  enabled,
  before,
  color,
}: HeatmapOverlayOptions) {
  const { tileUrl } = useHeatmapTiles(userId, enabled)
  const currentColor = useEffectEvent(() => color ?? loadHeatmapColor())

  useEffect(() => {
    const map = mapRef.current
    if (!map || !ready) return
    removeHeatmapLayers(map)
    if (!tileUrl) return
    const lowest = typeof before === 'string' ? before : before.find(id => map.getLayer(id))
    addHeatmapLayers(map, tileUrl, currentColor(), lowest)
  }, [mapRef, ready, styleVersion, tileUrl, before])

  useEffect(() => {
    const map = mapRef.current
    if (map && ready && color) updateHeatmapPaint(map, color)
  }, [mapRef, ready, color])
}
