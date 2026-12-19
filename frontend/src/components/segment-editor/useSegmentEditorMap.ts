import { useEffect, useRef, useState, type Dispatch, type RefObject, type SetStateAction } from 'react'
import { useQuery } from '@tanstack/react-query'
import * as maplibregl from '@/lib/maplibre'
// @ts-ignore — maplibre-gl-draw has no bundled TS types for default import
import MapboxDraw from 'maplibre-gl-draw'
import { apiClient } from '@/api/client'
import { useBaseMapStyle } from '@/hooks/useBaseMapStyle'
import { loadDefaultBaseStyle } from '@/lib/mapDefaults'
import { addHeatmapLayers, removeHeatmapLayers, buildHeatmapTileUrl, loadHeatmapColor } from '@/lib/mapHeatmap'
import { mapRequestTransform } from '@/lib/mapRequestTransform'
import type { SegmentEditorModalProps } from '../SegmentEditorModal'
import type { TrackPoint } from './TrackModeBottomBar'

export interface SegmentDrawControl {
  getAll(): GeoJSON.FeatureCollection
  set(features: GeoJSON.FeatureCollection): unknown
  deleteAll(): unknown
}

// The plugin bundles a different MapLibre type. Narrow that interoperability
// cast to the hooks which attach or remove the control.
function asMapControl(draw: SegmentDrawControl): maplibregl.IControl {
  return draw as unknown as maplibregl.IControl
}

interface SegmentEditorMapOptions {
  mode: SegmentEditorModalProps['mode']
  trackPoints: TrackPoint[]
  drawRef: RefObject<SegmentDrawControl | null>
  setDrawnCoords: Dispatch<SetStateAction<[number, number][]>>
}

// ── Arrow+Track layer helper (A2) ─────────────────────────────────────────────
// Adds direction-chevron symbols on the activity-track source.
// Called after the track source is added on initial style load and style restores.
function addArrowLayer(m: maplibregl.Map) {
  if (m.getLayer('activity-track-arrows')) return
  const arrowSvg = `<svg xmlns="http://www.w3.org/2000/svg" width="16" height="16" viewBox="0 0 16 16"><path d="M8 0 L16 8 L8 16 L8 10 L0 10 L0 6 L8 6 Z" fill="#fff" stroke="#333" stroke-width="1"/></svg>`
  const img = new Image(16, 16)
  img.onload = () => {
    if (!m.hasImage('arrow')) m.addImage('arrow', img)
    if (m.getLayer('activity-track-arrows')) return
    m.addLayer({
      id: 'activity-track-arrows',
      type: 'symbol',
      source: 'activity-track',
      layout: {
        'symbol-placement': 'line',
        'symbol-spacing': 100,
        'icon-image': 'arrow',
        'icon-size': 0.7,
        'icon-rotation-alignment': 'auto',
        'icon-allow-overlap': true,
      },
    })
  }
  img.onerror = () => {
    /* fallback: skip arrow layer */
  }
  img.src = 'data:image/svg+xml;charset=utf-8,' + encodeURIComponent(arrowSvg)
}

function addActivityTrackLayer(map: maplibregl.Map, trackPoints: TrackPoint[]) {
  map.addSource('activity-track', {
    type: 'geojson',
    data: {
      type: 'Feature',
      geometry: { type: 'LineString', coordinates: trackPoints.map(p => [p.lng, p.lat]) },
      properties: {},
    },
  })
  map.addLayer({
    id: 'activity-track-line',
    type: 'line',
    source: 'activity-track',
    layout: { 'line-join': 'round', 'line-cap': 'round' },
    paint: { 'line-color': '#6b7280', 'line-width': 4, 'line-opacity': 0.9 },
  })
  addArrowLayer(map)
}

export function useSegmentEditorMap({ mode, trackPoints, drawRef, setDrawnCoords }: SegmentEditorMapOptions) {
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
    isLoading: baseStyleLoading,
  } = useBaseMapStyle({ selectedKey: mapStyle })

  // Sync styleKey to DB reality once loaded: if the persisted key is no longer
  // in supportedBase (admin disabled it), fall back to supportedBase[0].
  useEffect(() => {
    if (!baseStyleLoading && supportedBase.length > 0 && !supportedBase.find(l => l.key === mapStyle)) {
      setMapStyle(supportedBase[0].key)
    }
  }, [baseStyleLoading, supportedBase, mapStyle])

  const resolvedStyleRef = useRef(resolvedStyle)
  const resolvedStyleKeyRef = useRef(resolvedStyleKey)
  resolvedStyleRef.current = resolvedStyle
  resolvedStyleKeyRef.current = resolvedStyleKey
  const hasStyle = resolvedStyle !== null
  const appliedStyleKeyRef = useRef<string | null>(null)
  const [heatmapOn, setHeatmapOn] = useState(false)

  // ── styleVersion: bumped by persistent style.load handler (A4) ───────────
  // Downstream effects that add custom layers depend on this so they re-run
  // after every setStyle() wipes the custom layer slate clean.
  const [styleVersion, setStyleVersion] = useState(0)

  // ── Camera-restore ref (A4) ────────────────────────────────────────────────
  // Populated just before setStyle(); the style.load handler reads + clears it.
  const pendingCameraRestoreRef = useRef<{ center: maplibregl.LngLat; zoom: number } | null>(null)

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
      setStyleVersion(v => v + 1)
    })

    map.on('load', () => {
      map.getCanvas().style.cursor = 'crosshair'

      // B3: resize first so fitBounds works correctly after layout is settled
      map.resize()

      // Fit bounds to track
      const current = trackPointsRef.current
      if (current && current.length > 1) {
        const lngs = current.map(p => p.lng)
        const lats = current.map(p => p.lat)
        map.fitBounds(
          [
            [Math.min(...lngs), Math.min(...lats)],
            [Math.max(...lngs), Math.max(...lats)],
          ],
          { padding: 40 },
        )
      }

      // Draw-mode: attach MapboxDraw
      if (mode === 'draw') {
        const draw: SegmentDrawControl = new MapboxDraw({
          displayControlsDefault: false,
          controls: { line_string: false, trash: false },
          defaultMode: 'draw_line_string',
          // Custom styles: thick grey line matching the activity-track-line (A1).
          // inactive = finalized line (simple_select), active = line being drawn.
          styles: [
            {
              id: 'gl-draw-line-inactive',
              type: 'line',
              filter: ['all', ['==', 'active', 'false'], ['==', '$type', 'LineString'], ['!=', 'mode', 'static']],
              layout: { 'line-cap': 'round', 'line-join': 'round' },
              paint: { 'line-color': '#6b7280', 'line-width': 4, 'line-opacity': 0.9 },
            },
            {
              id: 'gl-draw-line-active',
              type: 'line',
              filter: ['all', ['==', 'active', 'true'], ['==', '$type', 'LineString']],
              layout: { 'line-cap': 'round', 'line-join': 'round' },
              paint: { 'line-color': '#6b7280', 'line-width': 3, 'line-dasharray': [2, 2], 'line-opacity': 0.9 },
            },
            {
              id: 'gl-draw-point-active',
              type: 'circle',
              filter: ['all', ['==', '$type', 'Point'], ['==', 'meta', 'vertex']],
              paint: {
                'circle-radius': 5,
                'circle-color': '#ffffff',
                'circle-stroke-width': 2,
                'circle-stroke-color': '#6b7280',
              },
            },
          ],
        })
        map.addControl(asMapControl(draw))
        drawRef.current = draw

        const refreshCoords = () => {
          const all = draw.getAll()
          const feat = all.features.find((f: GeoJSON.Feature) => f.geometry.type === 'LineString')
          if (feat && feat.geometry.type === 'LineString') {
            setDrawnCoords(feat.geometry.coordinates as Array<[number, number]>)
          } else {
            setDrawnCoords([])
          }
        }
        const drawEvents: Array<keyof maplibregl.MapEventType> = [
          'draw.create' as keyof maplibregl.MapEventType,
          'draw.update' as keyof maplibregl.MapEventType,
          'draw.delete' as keyof maplibregl.MapEventType,
        ]
        for (const evt of drawEvents) {
          map.on(evt, refreshCoords)
        }
      }
    })

    return () => {
      if (drawRef.current) {
        try {
          map.removeControl(asMapControl(drawRef.current))
        } catch {
          /* ignore */
        }
        drawRef.current = null
      }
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
    if (!map || !resolvedStyle || !resolvedStyleKey || appliedStyleKeyRef.current === resolvedStyleKey) return
    appliedStyleKeyRef.current = resolvedStyleKey
    pendingCameraRestoreRef.current = { center: map.getCenter(), zoom: map.getZoom() }
    map.setStyle(resolvedStyle)
  }, [resolvedStyle, resolvedStyleKey])

  // ── Layer rebuild after style switch (A4) ─────────────────────────────────
  // setStyle() wipes all custom sources + layers. styleVersion bumps whenever
  // style.load fires (initial load + every setStyle()), causing this effect to
  // re-add every custom layer that should be present.
  // styleVersion === 0 means the initial load has not yet fired — skip to avoid
  // the race where map.isStyleLoaded() returns false.
  useEffect(() => {
    if (styleVersion === 0) return
    const map = mapRef.current
    if (!map) return

    // Own the activity-track source and layer on both initial style load and style restores.
    if (mode === 'track') {
      const current = trackPointsRef.current
      if (current && current.length >= 2 && !map.getSource('activity-track')) {
        addActivityTrackLayer(map, current)
      }
    }

    // Draw-mode: setStyle() wipes mapbox-gl-draw sources/layers without
    // re-firing map 'load', so re-attach the control and restore features.
    if (mode === 'draw' && drawRef.current && !map.getSource('mapbox-gl-draw-cold')) {
      const draw = drawRef.current
      const existingFeatures = draw.getAll()
      try {
        map.removeControl(asMapControl(draw))
      } catch {
        /* ignore */
      }
      map.addControl(asMapControl(draw))
      if (existingFeatures.features.length > 0) {
        draw.set(existingFeatures)
      }
    }

    // Re-add heatmap layers if active
    if (heatmapOn && currentUserId) {
      addHeatmapLayers(map, buildHeatmapTileUrl(currentUserId), loadHeatmapColor())
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [styleVersion]) // only styleVersion — other state is read via refs / stable closures

  // ── Heatmap toggle useEffect ──────────────────────────────────────────────
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    if (heatmapOn && currentUserId) {
      addHeatmapLayers(map, buildHeatmapTileUrl(currentUserId), loadHeatmapColor())
    } else {
      removeHeatmapLayers(map)
    }
  }, [heatmapOn, currentUserId, styleVersion])

  return {
    mapContainerRef,
    mapRef,
    trackPointsRef,
    hasStyle,
    styleVersion,
    mapStyle,
    setMapStyle,
    supportedBase,
    heatmapOn,
    setHeatmapOn,
  }
}
