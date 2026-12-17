import { useFullscreenChart } from './mapFullscreen/useFullscreenChart'
export { buildAllStreams, buildChartData } from './mapFullscreen/chartData'
import { useRef, useEffect, useMemo, useCallback, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useMetricColoring } from './activity/useMetricColoring'
import MapColorDropdown from './activity/MapColorDropdown'
import MapColorLegend from './activity/MapColorLegend'
import { buildTrackMapFitTarget } from './activity/trackMapZoom'
import { useEscapeKey } from '@/hooks/useEscapeKey'
import * as maplibregl from '@/lib/maplibre'
import 'maplibre-gl/dist/maplibre-gl.css'
import { mapRequestTransform } from '@/lib/mapRequestTransform'
import { useQuery } from '@tanstack/react-query'
import { listActivityPhotos, type ActivityPhoto } from '@/api/activityPhotos'
import { fetchActivityTrack } from '@/api/activities'
import { apiDownload } from '@/api/client'
import type { LngLatLike } from 'maplibre-gl'
import type { StreamPoint, GeoTag } from '@/api/types'
import { Mountain } from 'lucide-react'
import ColorPicker from '@/components/ColorPicker'
import { loadDefaultBaseStyle } from '@/lib/mapDefaults'
import { useBaseMapStyle } from '@/hooks/useBaseMapStyle'
import { apiClient } from '@/api/client'
import {
  addHeatmapLayers,
  removeHeatmapLayers,
  buildHeatmapTileUrl,
  loadHeatmapColor,
  saveHeatmapColor,
} from '@/lib/mapHeatmap'
import type { ZoomRange } from '@/components/ActivityCharts'
import { distanceInputUnit } from '@/lib/units'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import {
  normaliseSummitProperties,
  registerSummitMarkerImages,
  TRACK_SUMMIT_ICON_IMAGE_EXPRESSION,
} from '@/lib/summitMarkers'
import {
  applySummitLabelStyle,
  summitLabelColors,
  summitLabelLayout,
  summitLabelMode,
  summitLabelOffset,
  summitTextField,
} from '@/lib/summitLabels'
import { escapeHtml } from '@/lib/html'

// ── Types ─────────────────────────────────────────────────────────────────────

interface Props {
  streams: StreamPoint[]
  sportColor: string
  sportType: string
  subType?: string | null
  fitSportId?: number
  hasGps: boolean
  hasHighRateTrack?: boolean
  onClose: () => void
  activityId?: string
  /** Geo tags for summit/pass markers — same source as TrackMap. */
  geoTags?: GeoTag[]
}

const FULLSCREEN_SUMMITS_SOURCE = 'fullscreen-summits'
const FULLSCREEN_SUMMITS_LAYER = 'fullscreen-summits-layer'
// On-screen size of the fullscreen summit markers (images are 24 CSS px).
const FULLSCREEN_SUMMIT_ICON_PX = 22

// ── GPS gap filter for base-layer track ──────────────────────────────────────

const BASE_LAYER_GAP_THRESHOLD_M = 100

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

// ── Component ─────────────────────────────────────────────────────────────────

export default function MapFullscreen({
  streams,
  sportColor,
  sportType,
  subType,
  fitSportId,
  hasGps,
  hasHighRateTrack = false,
  onClose,
  activityId,
  geoTags,
}: Props) {
  const { t } = useTranslation()
  const { options: unitOptions, formatElevation } = useUnitFormatters()
  const mapContainerRef = useRef<HTMLDivElement>(null)
  const mapRef = useRef<maplibregl.Map | null>(null)
  const markerRef = useRef<maplibregl.Marker | null>(null)
  const photoMarkersRef = useRef<maplibregl.Marker[]>([])
  const photoBlobUrlsRef = useRef<string[]>([])

  const [zoomRange, setZoomRange] = useState<ZoomRange | null>(null)

  const [showPhotos, setShowPhotos] = useState(true)
  const [showSummits, setShowSummits] = useState(true)
  const [mapLoaded, setMapLoaded] = useState(false)
  const [mapInstance, setMapInstance] = useState<maplibregl.Map | null>(null)

  const [baseStyle, setBaseStyle] = useState<string>(loadDefaultBaseStyle)
  const {
    baseLayers: base,
    style: resolvedStyle,
    styleKey: resolvedStyleKey,
    isLoading: baseStyleLoading,
    layer: resolvedBaseLayer,
    flavor: baseFlavor,
  } = useBaseMapStyle({ selectedKey: baseStyle })
  // Activity summits are a subset: they never hide the offline map's peaks.
  const summitLabelField = useMemo(
    () => summitTextField(summitLabelMode(resolvedBaseLayer, false), unitOptions),
    [resolvedBaseLayer, unitOptions],
  )
  const summitLabelPaint = useMemo(
    () => summitLabelColors(resolvedBaseLayer, baseFlavor),
    [resolvedBaseLayer, baseFlavor],
  )

  // Map event handlers are registered once per map instance; they read the
  // current translation and unit formatter through these refs.
  const tRef = useRef(t)
  tRef.current = t
  const formatElevationRef = useRef(formatElevation)
  formatElevationRef.current = formatElevation

  // Sync baseStyle to DB reality once loaded: if the persisted key is no longer
  // in base (admin disabled it), fall back to base[0].
  useEffect(() => {
    if (!baseStyleLoading && base.length > 0 && !base.find(l => l.key === baseStyle)) {
      setBaseStyle(base[0].key)
    }
  }, [baseStyleLoading, base, baseStyle])

  // Refs kept current so the initMap closure (captured once) always sees
  // the latest resolved style even when layers/capabilities arrive after mount.
  const resolvedStyleRef = useRef(resolvedStyle)
  const resolvedStyleKeyRef = useRef(resolvedStyleKey)
  resolvedStyleRef.current = resolvedStyle
  resolvedStyleKeyRef.current = resolvedStyleKey
  const appliedStyleKeyRef = useRef<string | null>(null)

  // initMap is defined inside the mount-time useEffect (line ~337) and bails
  // early when `selectedBaseLayer` or `caps` haven't loaded yet (both are async
  // queries). The ResizeObserver only re-fires on container size changes — so
  // without an explicit retry, late-arriving layer/caps data leaves the map
  // permanently uninitialized (black screen until the user resizes the window).
  // This ref exposes initMap so a separate effect can retry once the data is in.
  const initMapRef = useRef<(() => void) | null>(null)

  const [showHeatmap, setShowHeatmap] = useState(false)
  const [heatmapColor, setHeatmapColor] = useState<string>(loadHeatmapColor)
  const [styleVersion, setStyleVersion] = useState(0)
  const pendingCameraRestoreRef = useRef<{ center: LngLatLike; zoom: number } | null>(null)
  const initialFitDoneRef = useRef(false)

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

  // Build coordinates for map
  const coordinates = useMemo(
    () =>
      streams
        .filter((s): s is StreamPoint & { lat: number; lng: number } => s.lat != null && s.lng != null)
        .map(s => [s.lng, s.lat] as [number, number]),
    [streams],
  )

  // Reuse cached high-rate track geometry only when explicitly flagged as high-rate.
  const shouldFetchHighRateTrack = Boolean(activityId && hasGps && coordinates.length >= 2 && hasHighRateTrack)
  const { data: highRateTrack } = useQuery({
    queryKey: ['activity-track', activityId],
    queryFn: () => fetchActivityTrack(activityId!),
    enabled: shouldFetchHighRateTrack,
    staleTime: 1000 * 60 * 5,
  })

  const metricColoring = useMetricColoring({
    streams,
    activity: { sport_type: sportType, sub_type: subType ?? null, fit_sport_id: fitSportId },
    hasGps,
    zoomRange,
    map: mapInstance,
    highRateCoordinates: shouldFetchHighRateTrack ? (highRateTrack?.coordinates ?? null) : null,
    styleVersion,
  })

  useEscapeKey(onClose)

  // Lock body scroll
  useEffect(() => {
    const prev = document.body.style.overflow
    document.body.style.overflow = 'hidden'
    return () => {
      document.body.style.overflow = prev
    }
  }, [])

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

      map.on('style.load', () => {
        if (pendingCameraRestoreRef.current) {
          map!.jumpTo(pendingCameraRestoreRef.current)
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
      ro.disconnect()
      initMapRef.current = null
      photoMarkersRef.current.forEach(m => m.remove())
      photoMarkersRef.current = []
      photoBlobUrlsRef.current.forEach(u => URL.revokeObjectURL(u))
      photoBlobUrlsRef.current = []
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
      center: map.getCenter() as LngLatLike,
      zoom: map.getZoom(),
    }
    map.setStyle(resolvedStyle)
  }, [resolvedStyle, resolvedStyleKey])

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
    if (!map || !mapLoaded) return

    // Remove existing photo markers + blob URLs
    photoMarkersRef.current.forEach(m => m.remove())
    photoMarkersRef.current = []
    photoBlobUrlsRef.current.forEach(u => URL.revokeObjectURL(u))
    photoBlobUrlsRef.current = []

    if (!showPhotos) return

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
      photoMarkersRef.current.push(marker)

      // Load thumbnail async
      const thumbUrl = photo.thumb_url
      if (thumbUrl) {
        apiDownload(thumbUrl)
          .then(({ blob }) => {
            const blobUrl = URL.createObjectURL(blob)
            photoBlobUrlsRef.current.push(blobUrl)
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

  // ── Move hover marker on map ──────────────────────────────────────────────
  const moveMarker = useCallback(
    (index: number | null) => {
      const map = mapRef.current
      if (!map || coordinates.length < 2) return

      const point = index != null ? streams[index] : null
      const hasPos = point?.lat != null && point?.lng != null

      if (hasPos) {
        const lngLat: [number, number] = [point.lng!, point.lat!]
        if (!markerRef.current) {
          const el = document.createElement('div')
          el.style.cssText =
            'width:12px;height:12px;border-radius:50%;background:#fff;border:2px solid #f97316;box-shadow:0 0 4px rgba(0,0,0,0.3);'
          markerRef.current = new maplibregl.Marker({ element: el }).setLngLat(lngLat).addTo(map)
        } else {
          markerRef.current.setLngLat(lngLat)
        }
      } else if (markerRef.current) {
        markerRef.current.remove()
        markerRef.current = null
      }
    },
    [coordinates, streams],
  )

  // ── Highlight map segment on zoom ─────────────────────────────────────────
  // Note: line-color/opacity overrides removed — useMetricColoring is authoritative for track-line
  // paint properties. Brush only does fitBounds zoom to the selected segment.
  const highlightMapSegment = useCallback(
    (startIdx: number, endIdx: number) => {
      const map = mapRef.current
      if (!map) return

      const applyHighlight = () => {
        const segCoords = streams
          .slice(startIdx, endIdx + 1)
          .filter((s): s is StreamPoint & { lat: number; lng: number } => s.lat != null && s.lng != null)
          .map(s => [s.lng, s.lat] as [number, number])

        if (segCoords.length >= 2) {
          const bounds = new maplibregl.LngLatBounds()
          for (const c of segCoords) bounds.extend(c)
          map.fitBounds(bounds, { padding: 50, maxZoom: 18, duration: 600 })
        }
      }

      if (map.isStyleLoaded()) applyHighlight()
      else map.once('load', applyHighlight)
    },
    [streams, metricColoring],
  )

  const clearMapHighlight = useCallback(() => {
    const map = mapRef.current
    if (!map) return

    // Note: line-color/opacity overrides removed — useMetricColoring is authoritative.
    const apply = () => {
      const target = buildTrackMapFitTarget(streams, coordinates, null)
      if (!target) return

      const bounds = new maplibregl.LngLatBounds()
      for (const c of target.coordinates) bounds.extend(c)
      map.fitBounds(bounds, { padding: 60, maxZoom: target.maxZoom, duration: 600 })
    }

    if (map.isStyleLoaded()) apply()
    else map.once('load', apply)
  }, [coordinates])

  const { chartContainerRef, xMode, isZoomed, handleResetZoom, switchXMode } = useFullscreenChart({
    streams,
    sportType,
    subType,
    setZoomRange,
    moveMarker,
    highlightMapSegment,
    clearMapHighlight,
  })

  return (
    <div className="fixed inset-0 z-50 flex flex-col bg-black overflow-hidden">
      {/* Map fills the space */}
      <div className="relative flex-1 min-h-0 overflow-hidden">
        <div ref={mapContainerRef} className="w-full h-full" />

        {/* Kartenstil-Tabs + Heatmap */}
        <div className="absolute top-3 left-3 z-10 flex items-center gap-1.5 flex-wrap">
          <div className="flex items-center gap-0.5 bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm rounded-lg shadow-md p-0.5">
            {base.map(l => (
              <button
                key={l.key}
                onClick={() => setBaseStyle(l.key)}
                className={[
                  'px-2 py-1 rounded-md text-xs font-medium transition-colors cursor-pointer',
                  baseStyle === l.key
                    ? 'bg-accent-DEFAULT text-white'
                    : 'text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-700',
                ].join(' ')}
              >
                {l.name}
              </button>
            ))}
          </div>
          <div className="flex items-center gap-1 bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm rounded-lg shadow-md px-2 py-1">
            <button
              onClick={() => setShowHeatmap(v => !v)}
              title={
                showHeatmap ? t('components.mapFullscreen.hideHeatmap') : t('components.mapFullscreen.showHeatmap')
              }
              className={[
                'flex items-center gap-1.5 text-xs font-medium rounded-md px-1.5 py-0.5 transition-colors cursor-pointer',
                showHeatmap
                  ? 'text-accent-DEFAULT'
                  : 'text-neutral-600 dark:text-neutral-300 hover:text-neutral-900 dark:hover:text-white',
              ].join(' ')}
            >
              <svg className="w-3.5 h-3.5" viewBox="0 0 24 24" fill="currentColor">
                <path d="M12 2C8.5 6 6 9 6 13a6 6 0 0012 0c0-2.5-1-4.5-2.5-6.5C14.5 8.5 13.5 10 13 12c-.5-1.5-.5-3 0-5.5C12.5 5 12.2 3.5 12 2z" />
              </svg>
              {t('components.mapFullscreen.heatmap')}
            </button>
            {showHeatmap && <ColorPicker value={heatmapColor} onChange={handleHeatmapColorChange} />}
          </div>

          {/* Metric color dropdown — sits right of the Heatmap control */}
          {hasGps && (
            <MapColorDropdown
              streams={streams}
              sportType={sportType}
              subType={subType}
              metric={metricColoring.metric}
              onChange={metricColoring.setMetric}
              modeByMetric={metricColoring.modeByMetric}
              setMode={metricColoring.setMode}
              zonesAvailable={metricColoring.zonesAvailable}
              effectiveMode={metricColoring.effectiveMode}
            />
          )}
        </div>

        {/* Metric color legend */}
        {hasGps && metricColoring.scale && (
          <div className="absolute bottom-3 left-3 z-10">
            <MapColorLegend scale={metricColoring.scale} />
          </div>
        )}

        {/* Summit toggle button (only if activity has summits/passes) */}
        {(geoTags ?? []).some(t => (t.category === 'summit' || t.category === 'pass') && t.lat != null) && (
          <button
            onClick={() => setShowSummits(v => !v)}
            title={showSummits ? t('trackMap.hideSummits') : t('trackMap.showSummits')}
            className={[
              // Position: left of the photo button (or in the photo slot if no photos).
              positionedPhotos.length > 0 ? 'absolute top-3 right-[9.5rem]' : 'absolute top-3 right-[6.5rem]',
              'z-10 flex items-center justify-center w-9 h-9',
              'rounded-lg backdrop-blur-sm shadow-md cursor-pointer transition-colors',
              showSummits
                ? 'bg-accent-DEFAULT text-white'
                : 'bg-white/90 dark:bg-neutral-800/90 text-neutral-600 dark:text-neutral-300 hover:bg-white dark:hover:bg-neutral-700',
            ].join(' ')}
          >
            <Mountain className="w-4 h-4" aria-hidden="true" />
          </button>
        )}

        {/* Photo toggle button (only if activity has positioned photos) */}
        {positionedPhotos.length > 0 && (
          <button
            onClick={() => setShowPhotos(v => !v)}
            title={showPhotos ? t('trackMap.hidePhotos') : t('trackMap.showPhotos')}
            className={[
              'absolute top-3 right-[6.5rem] z-10 flex items-center justify-center w-9 h-9',
              'rounded-lg backdrop-blur-sm shadow-md cursor-pointer transition-colors',
              showPhotos
                ? 'bg-accent-DEFAULT text-white'
                : 'bg-white/90 dark:bg-neutral-800/90 text-neutral-600 dark:text-neutral-300 hover:bg-white dark:hover:bg-neutral-700',
            ].join(' ')}
          >
            <svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 20 20" fill="currentColor" className="w-4 h-4">
              <path
                fillRule="evenodd"
                d="M1 5.25A2.25 2.25 0 013.25 3h13.5A2.25 2.25 0 0119 5.25v9.5A2.25 2.25 0 0116.75 17H3.25A2.25 2.25 0 011 14.75v-9.5zm1.5 5.81v3.69c0 .414.336.75.75.75h13.5a.75.75 0 00.75-.75v-2.69l-2.22-2.219a.75.75 0 00-1.06 0l-1.91 1.909.47.47a.75.75 0 11-1.06 1.06L6.53 8.091a.75.75 0 00-1.06 0l-2.97 2.97zM12 7a1 1 0 11-2 0 1 1 0 012 0z"
                clipRule="evenodd"
              />
            </svg>
          </button>
        )}

        {/* Close button */}
        <button
          onClick={onClose}
          className="absolute top-3 right-14 z-10 flex items-center justify-center w-9 h-9
                     rounded-lg bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm
                     text-neutral-700 dark:text-neutral-200 shadow-md cursor-pointer
                     hover:bg-white dark:hover:bg-neutral-700 transition-colors"
          title={t('components.mapFullscreen.closeEsc')}
        >
          <svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 20 20" fill="currentColor" className="w-5 h-5">
            <path d="M6.28 5.22a.75.75 0 00-1.06 1.06L8.94 10l-3.72 3.72a.75.75 0 101.06 1.06L10 11.06l3.72 3.72a.75.75 0 101.06-1.06L11.06 10l3.72-3.72a.75.75 0 00-1.06-1.06L10 8.94 6.28 5.22z" />
          </svg>
        </button>
      </div>

      {/* Overlay chart panel at the bottom */}
      <div className="relative z-10 bg-white/80 dark:bg-neutral-900/80 backdrop-blur-sm border-t border-neutral-200/50 dark:border-neutral-700/50">
        {/* Controls bar */}
        <div className="flex items-center justify-between px-4 py-1.5">
          <div className="flex items-center gap-2">
            {isZoomed && (
              <button
                onClick={handleResetZoom}
                className="cursor-pointer text-xs px-2.5 py-1 rounded-md bg-accent-100 text-orange-700 hover:bg-orange-200
                           dark:bg-orange-900/30 dark:text-orange-300 dark:hover:bg-orange-900/50 transition-colors"
              >
                {t('components.mapFullscreen.resetZoom')}
              </button>
            )}
          </div>
          <div className="flex items-center gap-2">
            <div className="flex rounded-md border border-neutral-300 dark:border-neutral-600 overflow-hidden text-xs">
              <button
                onClick={() => switchXMode('distance')}
                className={`cursor-pointer px-2.5 py-0.5 transition-colors ${
                  xMode === 'distance'
                    ? 'bg-neutral-800 text-white dark:bg-neutral-200 dark:text-neutral-900'
                    : 'text-neutral-500 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800'
                }`}
              >
                {distanceInputUnit(unitOptions.units)}
              </button>
              <button
                onClick={() => switchXMode('time')}
                className={`cursor-pointer px-2.5 py-0.5 transition-colors border-l border-neutral-300 dark:border-neutral-600 ${
                  xMode === 'time'
                    ? 'bg-neutral-800 text-white dark:bg-neutral-200 dark:text-neutral-900'
                    : 'text-neutral-500 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800'
                }`}
              >
                {t('components.mapFullscreen.time')}
              </button>
            </div>
          </div>
        </div>

        {/* Chart */}
        <div ref={chartContainerRef} className="h-[200px] w-full [&_canvas]:!cursor-crosshair" />
      </div>
    </div>
  )
}
