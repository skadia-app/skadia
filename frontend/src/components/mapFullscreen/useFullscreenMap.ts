import { useCallback, useEffect, useRef, useState } from 'react'
import type { TFunction } from 'i18next'
import * as maplibregl from '@/lib/maplibre'
import type { StreamPoint } from '@/api/types'
import type { UseBaseMapStyleResult } from '@/hooks/useBaseMapStyle'
import type { UnitFormatters } from '@/lib/useUnitFormatters'
import { mapRequestTransform } from '@/lib/mapRequestTransform'
import { registerSummitMarkerImages } from '@/lib/summitMarkers'
import { escapeHtml } from '@/lib/html'
import { FULLSCREEN_SUMMITS_LAYER } from './summitConstants'

const BASE_LAYER_GAP_THRESHOLD_M = 100

function readCamera(map: maplibregl.Map) {
  return {
    center: map.getCenter(),
    zoom: map.getZoom(),
    bearing: map.getBearing(),
    pitch: map.getPitch(),
    roll: map.getRoll(),
  }
}

type FullscreenCamera = ReturnType<typeof readCamera>
type PendingCameraRestore =
  | { kind: 'style'; camera: Pick<FullscreenCamera, 'center' | 'zoom'> }
  | { kind: 'fit'; camera: FullscreenCamera }

function sameCamera(a: FullscreenCamera, b: FullscreenCamera) {
  return (
    a.center.lng === b.center.lng &&
    a.center.lat === b.center.lat &&
    a.zoom === b.zoom &&
    a.bearing === b.bearing &&
    a.pitch === b.pitch &&
    a.roll === b.roll
  )
}

/**
 * Split a sequence of [lng, lat] points into segments at GPS teleport gaps.
 * A gap is detected when the distance_m delta between consecutive points
 * exceeds `threshold`. Returns an array of coordinate segments suitable for
 * a GeoJSON MultiLineString geometry.
 */
function splitTrackAtGaps(
  points: [number, number][],
  distancesM: number[],
  threshold = BASE_LAYER_GAP_THRESHOLD_M,
): [number, number][][] {
  const segments: [number, number][][] = []
  let current: [number, number][] = []
  for (let i = 0; i < points.length; i++) {
    if (i > 0 && Math.abs((distancesM[i] ?? 0) - (distancesM[i - 1] ?? 0)) > threshold) {
      if (current.length > 0) segments.push(current)
      current = []
    }
    current.push(points[i])
  }
  if (current.length > 0) segments.push(current)
  return segments
}

interface FullscreenMapInput {
  streams: StreamPoint[]
  coordinates: [number, number][]
  sportColor: string
  resolvedStyle: UseBaseMapStyleResult['style']
  resolvedStyleKey: UseBaseMapStyleResult['styleKey']
  t: TFunction
  formatElevation: UnitFormatters['formatElevation']
}

export function useFullscreenMapState() {
  const mapContainerRef = useRef<HTMLDivElement>(null)
  const mapRef = useRef<maplibregl.Map | null>(null)
  const photoCleanupRef = useRef<(() => void) | null>(null)
  const [mapLoaded, setMapLoaded] = useState(false)
  const [mapInstance, setMapInstance] = useState<maplibregl.Map | null>(null)
  const [styleVersion, setStyleVersion] = useState(0)
  return {
    mapContainerRef,
    mapRef,
    photoCleanupRef,
    mapLoaded,
    setMapLoaded,
    mapInstance,
    setMapInstance,
    styleVersion,
    setStyleVersion,
  }
}

// Register this after the coloring hook: its listeners must detach before the map is disposed.
export function useFullscreenMapLifecycle(
  state: ReturnType<typeof useFullscreenMapState>,
  { streams, coordinates, sportColor, resolvedStyle, resolvedStyleKey, t, formatElevation }: FullscreenMapInput,
) {
  const { mapContainerRef, mapRef, photoCleanupRef, setMapLoaded, setMapInstance, setStyleVersion } = state
  const pendingCameraRestoreRef = useRef<PendingCameraRestore | null>(null)
  const applyCameraFit = useCallback((map: maplibregl.Map, runFit: (duration: number) => void) => {
    const pendingRestore = pendingCameraRestoreRef.current
    if (!pendingRestore) {
      runFit(600)
      return
    }

    const before = readCamera(map)
    // Move before a later style.load can apply its defaults and interrupt the first frame.
    runFit(0)
    if (pendingCameraRestoreRef.current !== pendingRestore) return
    const camera = readCamera(map)
    // An unchanged camera may still receive style defaults. Keep its explicit target to restore.
    pendingCameraRestoreRef.current = sameCamera(before, camera) ? { kind: 'fit', camera } : null
  }, [])
  const initialFitDoneRef = useRef(false)
  // Map event handlers are registered once per map instance; they read the
  // current translation and unit formatter through these refs.
  const tRef = useRef(t)
  tRef.current = t
  const formatElevationRef = useRef(formatElevation)
  formatElevationRef.current = formatElevation

  // Refs kept current so the initMap closure (captured once) always sees
  // the latest resolved style even when layers/capabilities arrive after mount.
  const resolvedStyleRef = useRef(resolvedStyle)
  const resolvedStyleKeyRef = useRef(resolvedStyleKey)
  resolvedStyleRef.current = resolvedStyle
  resolvedStyleKeyRef.current = resolvedStyleKey
  const appliedStyleKeyRef = useRef<string | null>(null)

  // initMap is defined inside the mount effect and bails
  // early when `selectedBaseLayer` or `caps` haven't loaded yet (both are async
  // queries). The ResizeObserver only re-fires on container size changes — so
  // without an explicit retry, late-arriving layer/caps data leaves the map
  // permanently uninitialized (black screen until the user resizes the window).
  // This ref exposes initMap so a separate effect can retry once the data is in.
  const initMapRef = useRef<(() => void) | null>(null)

  // ── Initialize map ────────────────────────────────────────────────────────
  // MapLibre needs a container with non-zero dimensions. In a flex-col layout
  // the container may have 0×0 at mount time. We use ResizeObserver to defer
  // initialization until the browser has computed the layout, then keep
  // observing for future size changes (e.g. window resize).
  useEffect(() => {
    const el = mapContainerRef.current
    if (!el || coordinates.length < 2) return

    let map: maplibregl.Map | null = null
    let disposed = false
    let unregisterSummitImages: (() => void) | null = null
    let summitPopup: maplibregl.Popup | null = null

    const addTrackLayers = (m: maplibregl.Map) => {
      if (m.getSource('track')) return // guard: don't double-add

      // Build initial base-layer track with GPS-gap filter (teleport lines suppressed).
      // useMetricColoring will replace this data once the metric/scale is resolved.
      const gpsStreams = streams.filter(
        (s): s is StreamPoint & { lat: number; lng: number } => s.lat != null && s.lng != null,
      )
      const gpsPoints = gpsStreams.map(s => [s.lng, s.lat] as [number, number])
      const gpsDistancesM = gpsStreams.map(s => s.distance_m ?? 0)
      const segments = splitTrackAtGaps(gpsPoints, gpsDistancesM)
      const initialData: GeoJSON.FeatureCollection = {
        type: 'FeatureCollection',
        features: segments.map(seg => ({
          type: 'Feature',
          geometry: { type: 'LineString', coordinates: seg },
          properties: { inside: true, has_value: false },
        })),
      }

      m.addSource('track', {
        type: 'geojson',
        data: initialData,
      })
      m.addLayer({
        id: 'track-line',
        type: 'line',
        source: 'track',
        layout: { 'line-join': 'round', 'line-cap': 'round' },
        paint: { 'line-color': sportColor, 'line-width': 3, 'line-opacity': 0.85 },
      })

      if (!initialFitDoneRef.current) {
        const bounds = new maplibregl.LngLatBounds()
        for (const c of coordinates) bounds.extend(c)
        m.fitBounds(bounds, { padding: 60, maxZoom: 15 })
        initialFitDoneRef.current = true
      }
    }

    const initMap = () => {
      if (disposed || map) return
      if (el.clientWidth === 0 || el.clientHeight === 0) return

      const initStyle = resolvedStyleRef.current
      if (!initStyle) return
      appliedStyleKeyRef.current = resolvedStyleKeyRef.current

      map = new maplibregl.Map({
        container: el,
        style: initStyle,
        attributionControl: {},
        transformRequest: mapRequestTransform,
      })

      map.addControl(new maplibregl.NavigationControl(), 'top-right')
      unregisterSummitImages = registerSummitMarkerImages(map)

      // Click popup with summit name + category + elevation — same HTML shape
      // as TrackMap's track-summary popup. Registered once per map: layer
      // listeners survive setStyle and tolerate the layer being absent.
      const m = map
      const popup = new maplibregl.Popup({ closeButton: false, closeOnClick: true, offset: 10 })
      summitPopup = popup
      m.on('click', FULLSCREEN_SUMMITS_LAYER, e => {
        const props = e.features?.[0]?.properties
        if (!props) return
        const tr = tRef.current
        const fallbackLabel =
          props.category === 'pass'
            ? tr('components.mapFullscreen.poi.pass')
            : tr('components.mapFullscreen.poi.summit')
        const ele = props.ele_m != null ? ` · ${escapeHtml(formatElevationRef.current(Number(props.ele_m)))}` : ''
        popup
          .setLngLat(e.lngLat)
          .setHTML(
            `<span style="font-size:12px;font-weight:600">${escapeHtml(String(props.name || fallbackLabel))}</span><br><span style="font-size:11px;color:#6b7280">${escapeHtml(fallbackLabel)}${ele}</span>`,
          )
          .addTo(m)
      })
      m.on('mouseenter', FULLSCREEN_SUMMITS_LAYER, () => {
        m.getCanvas().style.cursor = 'pointer'
      })
      m.on('mouseleave', FULLSCREEN_SUMMITS_LAYER, () => {
        m.getCanvas().style.cursor = ''
      })

      map.on('load', () => {
        map!.resize()
        addTrackLayers(map!)
        setMapLoaded(true)
      })

      map.on('move', event => {
        const restore = pendingCameraRestoreRef.current
        // A later user gesture supersedes the fallback; style defaults do not.
        if (
          mapRef.current === m &&
          event.originalEvent &&
          restore?.kind === 'fit' &&
          !sameCamera(readCamera(m), restore.camera)
        ) {
          pendingCameraRestoreRef.current = null
        }
      })

      map.on('style.load', () => {
        if (pendingCameraRestoreRef.current) {
          map!.jumpTo(pendingCameraRestoreRef.current.camera)
          pendingCameraRestoreRef.current = null
        }
        addTrackLayers(map!)
        setStyleVersion(v => v + 1)
      })

      mapRef.current = map
      setMapInstance(map)
    }

    // Expose initMap to the late-arrival retry effect below.
    initMapRef.current = initMap

    // Observe container: init when sized, resize when dimensions change
    const ro = new ResizeObserver(() => {
      if (!map) {
        initMap()
      } else {
        map.resize()
      }
    })
    ro.observe(el)

    // Try immediately (container might already have dimensions)
    initMap()

    return () => {
      disposed = true
      pendingCameraRestoreRef.current = null
      ro.disconnect()
      initMapRef.current = null
      photoCleanupRef.current?.()
      unregisterSummitImages?.()
      summitPopup?.remove()
      summitPopup = null
      map?.remove()
      mapRef.current = null
      setMapInstance(null)
    }
  }, []) // eslint-disable-line react-hooks/exhaustive-deps

  // Retry initMap when the async queries (useMapLayers / useCapabilities)
  // resolve after mount. Without this, an empty `base[]` or missing `caps`
  // at mount time leaves the map permanently un-initialised — the only
  // existing trigger (ResizeObserver) doesn't fire on data changes.
  useEffect(() => {
    if (mapRef.current) return // already initialised — nothing to do
    initMapRef.current?.()
  }, [resolvedStyleKey])

  // ── Style switcher effect ─────────────────────────────────────────────────
  useEffect(() => {
    const map = mapRef.current
    if (!map || !resolvedStyle || !resolvedStyleKey || appliedStyleKeyRef.current === resolvedStyleKey) return
    appliedStyleKeyRef.current = resolvedStyleKey
    pendingCameraRestoreRef.current = {
      kind: 'style',
      camera: { center: map.getCenter(), zoom: map.getZoom() },
    }
    map.setStyle(resolvedStyle)
  }, [resolvedStyle, resolvedStyleKey])

  return applyCameraFit
}
