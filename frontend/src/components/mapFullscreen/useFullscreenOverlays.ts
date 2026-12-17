import { useEffect, useMemo, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import * as maplibregl from '@/lib/maplibre'
import { listActivityPhotos, type ActivityPhoto } from '@/api/activityPhotos'
import { apiClient, apiDownload } from '@/api/client'
import type { GeoTag } from '@/api/types'
import type { UseBaseMapStyleResult } from '@/hooks/useBaseMapStyle'
import type { UnitFormatOptions } from '@/lib/units'
import {
  addHeatmapLayers,
  removeHeatmapLayers,
  buildHeatmapTileUrl,
  loadHeatmapColor,
  saveHeatmapColor,
} from '@/lib/mapHeatmap'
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

  const { data: allPhotos = [] } = useQuery({
    queryKey: ['activity-photos', activityId],
    queryFn: () => listActivityPhotos(activityId!),
    enabled: !!activityId,
    staleTime: 1000 * 60 * 5,
  })
  const positionedPhotos = useMemo(
    () => allPhotos.filter((p): p is ActivityPhoto & { lat: number; lng: number } => p.lat != null && p.lng != null),
    [allPhotos],
  )

  // Activity summits are a subset: they never hide the offline map's peaks.
  const summitLabelField = useMemo(
    () => summitTextField(summitLabelMode(resolvedBaseLayer, false), unitOptions),
    [resolvedBaseLayer, unitOptions],
  )
  const summitLabelPaint = useMemo(
    () => summitLabelColors(resolvedBaseLayer, baseFlavor),
    [resolvedBaseLayer, baseFlavor],
  )

  // ── Heatmap effect ────────────────────────────────────────────────────────
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    removeHeatmapLayers(map)
    if (showHeatmap && userId) {
      addHeatmapLayers(map, buildHeatmapTileUrl(userId), heatmapColor, 'track-line')
    }
  }, [showHeatmap, heatmapColor, styleVersion, userId])

  // ── Heatmap color save handler ────────────────────────────────────────────
  const handleHeatmapColorChange = (hex: string) => {
    setHeatmapColor(hex)
    saveHeatmapColor(hex)
  }

  // ── Photo thumbnail markers ───────────────────────────────────────────────
  useEffect(() => {
    const map = mapRef.current
    if (!map || !mapLoaded || !showPhotos) return

    let active = true
    const markers: maplibregl.Marker[] = []
    const blobUrls: string[] = []
    const disposePhotos = () => {
      if (!active) return
      active = false
      markers.forEach(marker => marker.remove())
      blobUrls.forEach(url => URL.revokeObjectURL(url))
      if (photoCleanupRef.current === disposePhotos) photoCleanupRef.current = null
    }
    // The map lifecycle also uses this disposer before removing the map.
    photoCleanupRef.current = disposePhotos

    for (const photo of positionedPhotos) {
      // NOTE: Do NOT set position:relative on el — that would override
      // .maplibregl-marker's position:absolute and break zoom-stable positioning.
      const el = document.createElement('div')
      el.style.cssText = 'cursor:pointer;'

      const imgBox = document.createElement('div')
      imgBox.style.cssText =
        'width:40px;height:30px;border-radius:3px;border:2px solid white;overflow:hidden;background:#444;box-shadow:0 1px 4px rgba(0,0,0,0.4);'

      const tri = document.createElement('div')
      tri.style.cssText =
        'width:0;height:0;border-left:5px solid transparent;border-right:5px solid transparent;border-top:6px solid white;margin:0 auto;'

      el.appendChild(imgBox)
      el.appendChild(tri)

      const marker = new maplibregl.Marker({ element: el, anchor: 'bottom' })
        .setLngLat([photo.lng, photo.lat])
        .addTo(map)
      markers.push(marker)

      // Load thumbnail async
      const thumbUrl = photo.thumb_url
      if (thumbUrl) {
        apiDownload(thumbUrl)
          .then(({ blob }) => {
            if (!active) return
            const blobUrl = URL.createObjectURL(blob)
            blobUrls.push(blobUrl)
            const img = document.createElement('img')
            img.src = blobUrl
            img.style.cssText = 'width:100%;height:100%;object-fit:cover;display:block;'
            imgBox.innerHTML = ''
            imgBox.appendChild(img)
          })
          .catch(() => {
            /* ignore */
          })
      }
    }
    return disposePhotos
  }, [positionedPhotos, mapLoaded, showPhotos])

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
