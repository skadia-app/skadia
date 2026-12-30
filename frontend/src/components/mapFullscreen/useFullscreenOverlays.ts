import { useEffect, useMemo, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import * as maplibregl from '@/lib/maplibre'
import { apiClient } from '@/api/client'
import { useActivityPhotoMarkers, usePositionedActivityPhotos } from '../activity/useActivityMapPhotos'
import type { GeoTag } from '@/api/types'
import type { UseBaseMapStyleResult } from '@/hooks/useBaseMapStyle'
import type { UnitFormatOptions } from '@/lib/units'
import { useHeatmapOverlay } from '@/hooks/useHeatmapTiles'
import { loadHeatmapColor, saveHeatmapColor } from '@/lib/mapHeatmap'
import { normaliseSummitProperties, TRACK_SUMMIT_ICON_IMAGE_EXPRESSION } from '@/lib/summitMarkers'
import {
  applySummitLabelStyle,
  summitLabelColors,
  summitLabelLayout,
  summitLabelMode,
  summitLabelOffset,
  summitTextField,
} from '@/lib/summitLabels'
import { FULLSCREEN_SUMMITS_SOURCE, FULLSCREEN_SUMMITS_LAYER, FULLSCREEN_SUMMIT_ICON_PX } from './summitConstants'
import type { useFullscreenMapState } from './useFullscreenMap'

interface FullscreenOverlaysInput {
  mapState: ReturnType<typeof useFullscreenMapState>
  activityId?: string
  geoTags?: GeoTag[]
  resolvedBaseLayer: UseBaseMapStyleResult['layer']
  baseFlavor: UseBaseMapStyleResult['flavor']
  unitOptions: UnitFormatOptions
}

export function useFullscreenOverlays({
  mapState,
  activityId,
  geoTags,
  resolvedBaseLayer,
  baseFlavor,
  unitOptions,
}: FullscreenOverlaysInput) {
  const { mapRef, mapLoaded, styleVersion, photoCleanupRef } = mapState
  const [showPhotos, setShowPhotos] = useState(true)
  const [showSummits, setShowSummits] = useState(true)
  const [showHeatmap, setShowHeatmap] = useState(false)
  const [heatmapColor, setHeatmapColor] = useState<string>(loadHeatmapColor)

  const { data: meData } = useQuery({
    queryKey: ['me'],
    queryFn: () => apiClient<{ user_id: string }>('/me'),
    staleTime: Infinity,
  })
  const userId = meData?.user_id ?? ''

  const positionedPhotos = usePositionedActivityPhotos(activityId)

  // Activity summits are a subset: they never hide the offline map's peaks.
  const summitLabelField = useMemo(
    () => summitTextField(summitLabelMode(resolvedBaseLayer, false), unitOptions),
    [resolvedBaseLayer, unitOptions],
  )
  const summitLabelPaint = useMemo(
    () => summitLabelColors(resolvedBaseLayer, baseFlavor),
    [resolvedBaseLayer, baseFlavor],
  )

  useHeatmapOverlay({ mapRef, styleVersion, userId, enabled: showHeatmap, before: 'track-line', color: heatmapColor })

  // ── Heatmap color save handler ────────────────────────────────────────────
  const handleHeatmapColorChange = (hex: string) => {
    setHeatmapColor(hex)
    saveHeatmapColor(hex)
  }

  useActivityPhotoMarkers({
    mapRef,
    photoCleanupRef,
    positionedPhotos,
    enabled: mapLoaded && showPhotos,
    view: 'fullscreen',
  })

  // Summit/pass markers from the current geo tags. Every marker belongs to
  // this activity and uses the full slate look. Runs after each style load
  // (styleVersion) so the layer comes back after a base-map switch.
  const summitFeatures = useMemo<GeoJSON.FeatureCollection>(
    () => ({
      type: 'FeatureCollection',
      features: (geoTags ?? [])
        .filter(tag => (tag.category === 'summit' || tag.category === 'pass') && tag.lat != null && tag.lng != null)
        .map(tag => ({
          type: 'Feature' as const,
          geometry: { type: 'Point' as const, coordinates: [tag.lng!, tag.lat!] },
          properties: {
            ...normaliseSummitProperties({ name: tag.name, ele_m: tag.ele_m, ele: tag.ele, category: tag.category }),
            ele_m: tag.ele_m ?? tag.ele ?? null,
            category: tag.category,
          },
        })),
    }),
    [geoTags],
  )

  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    const source = map.getSource(FULLSCREEN_SUMMITS_SOURCE) as maplibregl.GeoJSONSource | undefined
    if (source) {
      source.setData(summitFeatures)
    } else {
      map.addSource(FULLSCREEN_SUMMITS_SOURCE, { type: 'geojson', data: summitFeatures })
    }
    if (!map.getLayer(FULLSCREEN_SUMMITS_LAYER)) {
      map.addLayer({
        id: FULLSCREEN_SUMMITS_LAYER,
        type: 'symbol',
        source: FULLSCREEN_SUMMITS_SOURCE,
        layout: {
          'icon-image': TRACK_SUMMIT_ICON_IMAGE_EXPRESSION,
          // Larger than TrackMap's default — fullscreen has more room.
          'icon-size': FULLSCREEN_SUMMIT_ICON_PX / 24,
          'icon-allow-overlap': true,
          'icon-ignore-placement': true,
          ...summitLabelLayout(summitLabelField, summitLabelOffset(FULLSCREEN_SUMMIT_ICON_PX)),
        },
        paint: {
          'icon-opacity': 0.9,
          'text-opacity': 0.9,
          ...summitLabelPaint,
          'text-halo-width': 1,
        },
      })
    }
    applySummitLabelStyle(map, FULLSCREEN_SUMMITS_LAYER, summitLabelField, summitLabelPaint)
  }, [styleVersion, summitFeatures, summitLabelField, summitLabelPaint])

  // Summit-layer visibility — toggleable via toolbar button. styleVersion:
  // setStyle drops and re-adds the layer, which must keep the toggle state.
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    if (map.getLayer(FULLSCREEN_SUMMITS_LAYER)) {
      map.setLayoutProperty(FULLSCREEN_SUMMITS_LAYER, 'visibility', showSummits ? 'visible' : 'none')
    }
  }, [showSummits, styleVersion, summitFeatures])

  return {
    positionedPhotos,
    showPhotos,
    setShowPhotos,
    showSummits,
    setShowSummits,
    showHeatmap,
    setShowHeatmap,
    heatmapColor,
    handleHeatmapColorChange,
  }
}
