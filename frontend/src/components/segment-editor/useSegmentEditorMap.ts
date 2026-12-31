import { useCallback, useEffect, useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import * as maplibregl from '@/lib/maplibre'
import { apiClient } from '@/api/client'
import { useBaseMapStyle } from '@/hooks/useBaseMapStyle'
import { applyMapStyle } from '@/lib/applyMapStyle'
import { loadDefaultBaseStyle } from '@/lib/mapDefaults'
import { useHeatmapColor } from '@/hooks/useHeatmapColor'
import { useHeatmapOverlay } from '@/hooks/useHeatmapTiles'
import { DRAG_TOLERANCE_PX } from '@/lib/mapPointDrag'
import { mapRequestTransform } from '@/lib/mapRequestTransform'
import type { SegmentEditorModalProps } from '../SegmentEditorModal'
import type { TrackPoint } from './TrackModeBottomBar'
import { DRAWN_LINE_CASING_LAYER } from './useSegmentDrawingMap'

/** Shows the direction of the activity, and of what is selected from it. */
export const ACTIVITY_TRACK_ARROWS_LAYER = 'activity-track-arrows'

/** The finish of a lap course. Layers of the base map cannot have a colon in their name. */
export const LAP_FINISH_LAYER = 'editor:lap-finish'

/** Points on the track, which the arrows must not cover. */
const TRACK_POINT_LAYERS = ['course-ends', 'hover-point-marker', LAP_FINISH_LAYER]

/** The lowest layer of each mode. */
const OVERLAY_LAYERS = [
  'course-current-casing',
  'activity-track-line',
  DRAWN_LINE_CASING_LAYER,
  'checkpoint-display-line',
]

interface SegmentEditorMapOptions {
  mode: SegmentEditorModalProps['mode'] | 'course'
  /** In the direction the track is shown in. */
  trackPoints: TrackPoint[]
}

// ── Arrow+Track layer helper (A2) ─────────────────────────────────────────────
// Adds direction-chevron symbols on the activity-track source.
// Called after the track source is added on initial style load and style restores.
export function addArrowLayer(m: maplibregl.Map, source = 'activity-track') {
  if (m.getLayer(ACTIVITY_TRACK_ARROWS_LAYER)) return
  const arrowSvg = `<svg xmlns="http://www.w3.org/2000/svg" width="16" height="16" viewBox="0 0 16 16"><path d="M8 0 L16 8 L8 16 L8 10 L0 10 L0 6 L8 6 Z" fill="#fff" stroke="#333" stroke-width="1"/></svg>`
  const img = new Image(16, 16)
  img.onload = () => {
    if (!m.getSource(source)) return
    if (!m.hasImage('arrow')) m.addImage('arrow', img)
    if (m.getLayer(ACTIVITY_TRACK_ARROWS_LAYER)) return
    const lowestPoint = TRACK_POINT_LAYERS.find(id => m.getLayer(id))
    const arrows: maplibregl.AddLayerObject = {
      id: ACTIVITY_TRACK_ARROWS_LAYER,
      type: 'symbol',
      source,
      layout: {
        'symbol-placement': 'line',
        'symbol-spacing': 100,
        'icon-image': 'arrow',
        'icon-size': 0.7,
        'icon-rotation-alignment': 'auto',
        'icon-allow-overlap': true,
      },
    }
    m.addLayer(arrows, lowestPoint)
  }
  img.onerror = () => {
    /* fallback: skip arrow layer */
  }
  img.src = 'data:image/svg+xml;charset=utf-8,' + encodeURIComponent(arrowSvg)
}

function showActivityTrack(map: maplibregl.Map, trackPoints: TrackPoint[]) {
  const data: GeoJSON.Feature = {
    type: 'Feature',
    geometry: { type: 'LineString', coordinates: trackPoints.map(p => [p.lng, p.lat]) },
    properties: {},
  }
  const source = map.getSource('activity-track') as maplibregl.GeoJSONSource | undefined
  if (source) {
    source.setData(data)
    return
  }
  map.addSource('activity-track', { type: 'geojson', data })
  map.addLayer({
    id: 'activity-track-line',
    type: 'line',
    source: 'activity-track',
    layout: { 'line-join': 'round', 'line-cap': 'round' },
    paint: { 'line-color': '#6b7280', 'line-width': 4, 'line-opacity': 0.9 },
  })
  addArrowLayer(map)
}

export function useSegmentEditorMap({ mode, trackPoints }: SegmentEditorMapOptions) {
  // ── User-ID (for heatmap tile auth) ──────────────────────────────────────
  const { data: meData } = useQuery({
    queryKey: ['me'],
    queryFn: () => apiClient<{ user_id: string }>('/me'),
    staleTime: Infinity,
  })
  const currentUserId = meData?.user_id ?? ''

  // ── Map state ─────────────────────────────────────────────────────────────
  const mapContainerRef = useRef<HTMLDivElement | null>(null)
  const mapRef = useRef<maplibregl.Map | null>(null)
  const trackPointsRef = useRef(trackPoints)
  useEffect(() => {
    trackPointsRef.current = trackPoints
  }, [trackPoints])
  const [mapStyle, setMapStyle] = useState<string>(loadDefaultBaseStyle)
  const {
    baseLayers: supportedBase,
    style: resolvedStyle,
    styleKey: resolvedStyleKey,
    selectedKey,
  } = useBaseMapStyle({ selectedKey: mapStyle })

  const resolvedStyleRef = useRef(resolvedStyle)
  const resolvedStyleKeyRef = useRef(resolvedStyleKey)
  resolvedStyleRef.current = resolvedStyle
  resolvedStyleKeyRef.current = resolvedStyleKey
  const hasStyle = resolvedStyle !== null
  const appliedStyleKeyRef = useRef<string | null>(null)
  const [heatmapOn, setHeatmapOn] = useState(false)
  const [heatmapColor, changeHeatmapColor] = useHeatmapColor()

  // ── styleVersion: bumped by persistent style.load handler (A4) ───────────
  // Downstream effects that add custom layers depend on this so they re-run
  // after every setStyle() wipes the custom layer slate clean.
  const [styleVersion, setStyleVersion] = useState(0)
  const styleCountRef = useRef(0)

  // ── Camera-restore ref (A4) ────────────────────────────────────────────────
  // Populated just before setStyle(); the style.load handler reads + clears it.
  const pendingCameraRestoreRef = useRef<{ center: maplibregl.LngLat; zoom: number } | null>(null)
  const cameraTakenRef = useRef(false)
  /** Call before moving the map: neither the opening view nor a restored one may follow. */
  const takeCamera = useCallback(() => {
    cameraTakenRef.current = true
    pendingCameraRestoreRef.current = null
  }, [])

  // ── Map Init useEffect ────────────────────────────────────────────────────
  // Fires ONCE. Map style changes are handled by a separate effect (mapStyle dep)
  // via setStyle(). A persistent style.load handler restores camera + bumps
  // styleVersion so custom layers are rebuilt without full map recreation.
  useEffect(() => {
    const container = mapContainerRef.current
    if (!container || mapRef.current) return

    const pts = trackPointsRef.current
    const initialCenter: [number, number] = pts && pts.length > 0 ? [pts[0].lng, pts[0].lat] : [11.0, 48.0]

    const initStyle = resolvedStyleRef.current
    if (!initStyle) return
    appliedStyleKeyRef.current = resolvedStyleKeyRef.current

    const map = new maplibregl.Map({
      container,
      style: initStyle,
      center: initialCenter,
      zoom: 12,
      transformRequest: mapRequestTransform,
      clickTolerance: DRAG_TOLERANCE_PX,
    })
    mapRef.current = map

    // Persistent style.load handler (A4): fires on every setStyle() call.
    // Restores camera position saved before the style switch, then bumps
    // styleVersion so downstream effects rebuild the custom overlay layers.
    map.on('style.load', () => {
      if (pendingCameraRestoreRef.current) {
        map.jumpTo(pendingCameraRestoreRef.current)
        pendingCameraRestoreRef.current = null
      }
      map.resize()
      styleCountRef.current += 1
      setStyleVersion(styleCountRef.current)
    })

    // The map takes no sources or layers while it builds a style anew, and laps can
    // arrive just then. It keeps the old style, and says nothing here, while it
    // fetches another one, if that fails, and if it only applies the differences.
    map.on('styledataloading', () => setStyleVersion(0))

    map.on('load', () => {
      map.getCanvas().style.cursor = 'crosshair'

      // B3: resize first so fitBounds works correctly after layout is settled
      map.resize()

      // Fit bounds to track. The map loads only once its tiles are there, so it can have moved on before.
      if (cameraTakenRef.current) return
      const current = trackPointsRef.current
      if (current && current.length > 1) {
        let west = Infinity,
          east = -Infinity,
          south = Infinity,
          north = -Infinity
        for (const { lng, lat } of current) {
          west = Math.min(west, lng)
          east = Math.max(east, lng)
          south = Math.min(south, lat)
          north = Math.max(north, lat)
        }
        map.fitBounds(
          [
            [west, south],
            [east, north],
          ],
          { padding: openingPadding(container) },
        )
      }
    })

    return () => {
      map.remove()
      mapRef.current = null
    }
    // Wait for a basemap before creating the map. A different style on the same
    // map is handled by the style-switch effect below.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [hasStyle])

  // ── Map style switch (A4) ──────────────────────────────────────────────────
  // When mapStyle changes, save camera position then call setStyle().
  // The persistent style.load handler (registered in map init) restores camera
  // and bumps styleVersion, which triggers the layer-rebuild effect below.
  useEffect(() => {
    const map = mapRef.current
    applyMapStyle(map, resolvedStyle, resolvedStyleKey, appliedStyleKeyRef, () => {
      pendingCameraRestoreRef.current = { center: map!.getCenter(), zoom: map!.getZoom() }
    })
  }, [resolvedStyle, resolvedStyleKey])

  // ── Layer rebuild after style switch (A4) ─────────────────────────────────
  // setStyle() wipes all custom sources + layers. styleVersion bumps whenever
  // style.load fires (initial load + every setStyle()), causing this effect to
  // re-add every custom layer that should be present.
  // styleVersion === 0 means that a style is still loading — skip to avoid
  // the race where map.isStyleLoaded() returns false.
  useEffect(() => {
    if (styleVersion === 0) return
    const map = mapRef.current
    if (!map) return

    // Own the activity-track source and layer on both initial style load and style restores.
    // The direction arrows follow the order of the points.
    if ((mode === 'track' || mode === 'lap') && trackPoints.length >= 2) showActivityTrack(map, trackPoints)
  }, [mode, trackPoints, styleVersion])

  useHeatmapOverlay({
    mapRef,
    styleVersion,
    userId: currentUserId,
    enabled: heatmapOn,
    before: OVERLAY_LAYERS,
    color: heatmapColor,
  })

  return {
    mapContainerRef,
    mapRef,
    hasStyle,
    styleVersion,
    takeCamera,
    selectedKey,
    setMapStyle,
    supportedBase,
    heatmapOn,
    setHeatmapOn,
    heatmapColor,
    changeHeatmapColor,
  }
}

// Leave room for the search field and attribution plus the draggable rings.
// Scale both insets together on a short map, always leaving room for the line.
export function openingPadding({ clientHeight, clientWidth }: HTMLElement) {
  const scale = Math.min(1, (clientHeight * 0.8) / (80 + 60))
  const side = Math.min(40, clientWidth * 0.25)
  return { top: Math.floor(80 * scale), bottom: Math.floor(60 * scale), left: side, right: side }
}
