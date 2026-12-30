import { applyMapStyle } from '@/lib/applyMapStyle'
import * as maplibregl from '@/lib/maplibre'
import { mapRequestTransform } from '@/lib/mapRequestTransform'
import { useBaseMapStyle } from '@/hooks/useBaseMapStyle'
import 'maplibre-gl/dist/maplibre-gl.css'
import { useRef, useState, useEffect, useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchActivityTrack } from '@/api/activities'
import type { StreamPoint, GeoTag, ActivityStop } from '@/api/types'
import type { CoordRange } from '@/api/routes'
import type { ZoomRange } from '@/components/ActivityCharts'
import { Mountain } from 'lucide-react'
import { useMetricColoring } from './useMetricColoring'
import { useActivityPhotoMarkers, usePositionedActivityPhotos } from './useActivityMapPhotos'
import MapColorDropdown from './MapColorDropdown'
import MapColorLegend from './MapColorLegend'
import ScaleLegend from '@/components/shared/scale-legend/ScaleLegend'
import type { HighlightedPoi, HighlightedPoiHoverKind } from './highlightedPois'
import { mapToolbarButtonClass } from './mapToolbarButton'
import { trackMapDecorations } from './trackMapDecorations'
import { useTrackSummaryOverlays } from './useTrackSummaryOverlays'
import { useTrackRangeHighlights, type SurfaceHighlightKey } from './trackMapRangeLayers'
import { useTrackLocationPinMap, type TrackLocationPin } from './useTrackLocationPinMap'
import { useTrackMapHover, useTrackMapZoom } from './trackMapChartInteraction'

export type { HighlightedPoi, HighlightedPoiCategory, HighlightedPoiHoverKind } from './highlightedPois'

export type { SurfaceHighlightKey } from './trackMapRangeLayers'

interface TrackMapProps {
  activityId?: string
  streams: StreamPoint[]
  streamsLoading?: boolean
  hoverIndex: number | null
  sportColor: string
  sportType: string
  subType?: string | null
  fitSportId?: number
  fitSubSportId?: number
  hasGps: boolean
  /** True only when activity_tracks.track_full stores sub-second high-rate GPS vertices. */
  hasHighRateTrack?: boolean
  zoomRange: ZoomRange | null
  onMaximize: () => void
  geoTags?: GeoTag[]
  stops?: ActivityStop[]
  highlightedPois?: HighlightedPoi[]
  highlightedPoiHoverKind?: HighlightedPoiHoverKind | null
  /** Active hover/pin from SurfacesSection — drives the map line-highlight overlay. */
  surfaceHighlight?: SurfaceHighlightKey
  /** Map raw OSM surface type → coord-index ranges into the resampled track. */
  surfaceRanges?: Record<string, CoordRange[]> | null
  /** Map raw OSM highway type → coord-index ranges into the resampled track. */
  highwayRanges?: Record<string, CoordRange[]> | null
  locationPin?: TrackLocationPin
  /**
   * Resampling interval in metres from the API response (resample_spacing_m field).
   * Falls back to the local RESAMPLE_SPACING_M constant when absent (older backends).
   * Must match the interval used when building surface_ranges / highway_ranges.
   */
  resampleSpacingM?: number | null
  /**
   * Active scale kind from ScaleBadge hover/pin (sac | mtb | vf).
   * When set, all ranges for that scale are rendered in rainbow colours + ScaleLegend.
   */
  scaleHighlight?: 'sac' | 'mtb' | 'vf' | null
  /** Ranges for the active scale kind (sac_ranges / mtb_ranges / vf_ranges from API). */
  scaleRanges?: Record<string, CoordRange[]> | null
  /** Whether vf_unknown_ranges exist — passed to ScaleLegend for K? indicator. */
  hasUnknownVf?: boolean
}

export default function TrackMap({
  activityId,
  streams,
  streamsLoading,
  hoverIndex,
  sportColor,
  sportType,
  subType,
  fitSportId,
  fitSubSportId,
  hasGps,
  hasHighRateTrack = false,
  zoomRange,
  onMaximize,
  geoTags,
  stops,
  highlightedPois = [],
  highlightedPoiHoverKind = null,
  surfaceHighlight = null,
  surfaceRanges = null,
  highwayRanges = null,
  locationPin,
  resampleSpacingM,
  scaleHighlight = null,
  scaleRanges = null,
  hasUnknownVf = false,
}: TrackMapProps) {
  const { t } = useTranslation()
  const mapContainerRef = useRef<HTMLDivElement>(null)
  const mapRef = useRef<maplibregl.Map | null>(null)
  const markerRef = useRef<maplibregl.Marker | null>(null)
  const photoCleanupRef = useRef<(() => void) | null>(null)

  const [showPhotos, setShowPhotos] = useState(true)
  const [showSummits, setShowSummits] = useState(true)
  const [mapLoaded, setMapLoaded] = useState(false)
  const [mapInstance, setMapInstance] = useState<maplibregl.Map | null>(null)
  const positionedPhotos = usePositionedActivityPhotos(activityId)

  // Build coordinate list for bounds computation — memoized to avoid recomputation on every hover render
  const { coordinates, hasTrack } = useMemo(() => {
    const coordinates = streams
      .filter((s): s is StreamPoint & { lat: number; lng: number } => s.lat != null && s.lng != null)
      .map(s => [s.lng, s.lat] as [number, number])
    const hasTrack = coordinates.length >= 2
    return { coordinates, hasTrack }
  }, [streams])

  const [styleVersion, setStyleVersion] = useState(0)
  const {
    style: resolvedStyle,
    styleKey: resolvedStyleKey,
    layer: resolvedBaseLayer,
    flavor: baseFlavor,
  } = useBaseMapStyle()
  const resolvedStyleRef = useRef(resolvedStyle)
  const resolvedStyleKeyRef = useRef(resolvedStyleKey)
  resolvedStyleRef.current = resolvedStyle
  resolvedStyleKeyRef.current = resolvedStyleKey
  const hasStyle = resolvedStyle !== null
  const appliedStyleKeyRef = useRef<string | null>(null)

  // Fetch high-rate track geometry ONLY when the backend explicitly flagged
  // activity_tracks.is_high_rate = true (zero extra requests for standard 1 Hz
  // activities, and never resurrects deleted GPS outliers from stale tracks).
  const shouldFetchHighRateTrack = Boolean(activityId && hasGps && !streamsLoading && hasTrack && hasHighRateTrack)
  const { data: highRateTrack } = useQuery({
    queryKey: ['activity-track', activityId],
    queryFn: () => fetchActivityTrack(activityId!),
    enabled: shouldFetchHighRateTrack,
    staleTime: 1000 * 60 * 5,
  })

  const metricColoring = useMetricColoring({
    streams,
    activity: {
      sport_type: sportType,
      sub_type: subType ?? null,
      fit_sport_id: fitSportId,
      fit_sub_sport_id: fitSubSportId,
    },
    hasGps,
    zoomRange,
    map: mapInstance,
    highRateCoordinates: shouldFetchHighRateTrack ? (highRateTrack?.coordinates ?? null) : null,
    styleVersion,
  })

  // Initialize map
  useEffect(() => {
    const initStyle = resolvedStyleRef.current
    if (!mapContainerRef.current || !hasTrack || !initStyle) return
    appliedStyleKeyRef.current = resolvedStyleKeyRef.current

    // Previous map instance was destroyed in cleanup — any markerRef pointing to it is invalid
    markerRef.current = null

    const map = new maplibregl.Map({
      container: mapContainerRef.current,
      style: initStyle,
      attributionControl: {},
      transformRequest: mapRequestTransform,
    })

    map.addControl(new maplibregl.NavigationControl(), 'top-right')
    const decorations = trackMapDecorations(map, { streams, sportColor, stops, geoTags })
    let fitDone = false
    const addTrackOverlays = () => {
      decorations.apply()
      if (!fitDone) {
        const bounds = new maplibregl.LngLatBounds()
        for (const c of coordinates) bounds.extend(c)
        map.fitBounds(bounds, { padding: 40, maxZoom: 15 })
        fitDone = true
      }

      setMapLoaded(true)
      setStyleVersion(v => v + 1)
    }

    map.on('style.load', addTrackOverlays)
    map.on('load', addTrackOverlays)

    mapRef.current = map
    setMapInstance(map)
    return () => {
      photoCleanupRef.current?.()
      decorations.dispose()
      setMapInstance(null)
      map.remove()
      mapRef.current = null
    }
  }, [hasTrack, hasStyle]) // eslint-disable-line react-hooks/exhaustive-deps

  // Re-style main track map when base layer / theme / language changes.
  useEffect(() => {
    const map = mapRef.current
    if (mapLoaded && map?.getLayer('highlight-line')) map.setPaintProperty('highlight-line', 'line-color', sportColor)
  }, [mapLoaded, sportColor, styleVersion])

  useEffect(() => {
    applyMapStyle(mapRef.current, resolvedStyle, resolvedStyleKey, appliedStyleKeyRef)
  }, [resolvedStyle, resolvedStyleKey])

  const hasSummarySummitPois = useTrackSummaryOverlays({
    t,
    mapRef,
    mapLoaded,
    hasTrack,
    styleVersion,
    highlightedPois,
    highlightedPoiHoverKind,
    resolvedBaseLayer,
    baseFlavor,
    showSummits,
  })
  useTrackRangeHighlights({
    mapRef,
    mapLoaded,
    hasTrack,
    styleVersion,
    coordinates,
    resampleSpacingM,
    surfaceHighlight,
    surfaceRanges,
    highwayRanges,
    scaleHighlight,
    scaleRanges,
  })
  const locationPinMapContainerRef = useTrackLocationPinMap(locationPin, resolvedStyle, resolvedStyleKey)
  useTrackMapHover({ mapRef, markerRef, hasTrack, streams, hoverIndex })

  useActivityPhotoMarkers({
    mapRef,
    photoCleanupRef,
    positionedPhotos,
    enabled: mapLoaded && showPhotos && positionedPhotos.length > 0,
    view: 'detail',
    expectedMap: mapInstance,
  })

  useTrackMapZoom({ mapRef, hasTrack, mapLoaded, streams, coordinates, sportColor, zoomRange })

  if (!hasGps) {
    if (locationPin) {
      return (
        <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 overflow-hidden h-48 relative">
          <div ref={locationPinMapContainerRef} className="w-full h-full" />
          <div className="absolute top-2 left-2 flex items-center gap-1.5 bg-white/90 dark:bg-neutral-900/90 rounded-full px-2.5 py-1 text-xs font-medium shadow-sm pointer-events-none">
            <svg
              className="w-3 h-3 shrink-0"
              style={{ color: locationPin.color }}
              viewBox="0 0 20 20"
              fill="currentColor"
            >
              <path
                fillRule="evenodd"
                d="M9.69 18.933l.003.001C9.89 19.02 10 19 10 19s.11.02.308-.066l.002-.001.006-.003.018-.008a5.741 5.741 0 00.281-.14c.186-.096.446-.24.757-.433.62-.384 1.445-.966 2.274-1.765C15.302 15.957 17 13.514 17 10c0-3.866-3.582-7-8-7S2 6.134 2 10c0 3.514 1.698 5.957 3.355 7.584a13.731 13.731 0 002.273 1.765 11.842 11.842 0 00.757.433 5.766 5.766 0 00.282.14l.018.008.006.003zM10 11.25a1.25 1.25 0 100-2.5 1.25 1.25 0 000 2.5z"
                clipRule="evenodd"
              />
            </svg>
            <span className="text-neutral-700 dark:text-neutral-300">{locationPin.name}</span>
          </div>
        </div>
      )
    }
    return (
      <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 bg-neutral-50 dark:bg-neutral-900/50 flex items-center justify-center h-48">
        <span className="text-sm text-neutral-400">{t('trackMap.noGps')}</span>
      </div>
    )
  }

  if (!hasTrack) {
    if (streamsLoading !== false) {
      return (
        <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 bg-neutral-50 dark:bg-neutral-900/50 flex items-center justify-center h-48">
          <span className="text-sm text-neutral-400">{t('trackMap.loadingMapData')}</span>
        </div>
      )
    }
    return (
      <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 bg-neutral-50 dark:bg-neutral-900/50 flex flex-col items-center justify-center h-48 gap-1">
        <span className="text-sm text-neutral-400">{t('trackMap.gpsUnavailable')}</span>
        <span className="text-xs text-neutral-400">{t('trackMap.recomputeHint')}</span>
      </div>
    )
  }

  return (
    <div className="relative rounded-xl border border-neutral-200 dark:border-neutral-800 overflow-hidden">
      <div ref={mapContainerRef} className="h-[400px] w-full" />

      {/* Toolbar top-left */}
      <div className="absolute top-3 left-3 z-10 flex gap-2">
        {/* Maximize */}
        <button onClick={onMaximize} className={mapToolbarButtonClass()} title={t('trackMap.maximize')}>
          <svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 20 20" fill="currentColor" className="w-4 h-4">
            <path d="M13.28 7.78l3.22-3.22v2.69a.75.75 0 001.5 0v-4.5a.75.75 0 00-.75-.75h-4.5a.75.75 0 000 1.5h2.69l-3.22 3.22a.75.75 0 001.06 1.06zM2 17.25v-4.5a.75.75 0 011.5 0v2.69l3.22-3.22a.75.75 0 011.06 1.06L4.56 16.5h2.69a.75.75 0 010 1.5h-4.5a.75.75 0 01-.75-.75z" />
          </svg>
        </button>

        {/* Photo toggle — only shown when activity has positioned photos */}
        {positionedPhotos.length > 0 && (
          <button
            onClick={() => setShowPhotos(p => !p)}
            className={mapToolbarButtonClass(showPhotos)}
            title={showPhotos ? t('trackMap.hidePhotos') : t('trackMap.showPhotos')}
          >
            <svg viewBox="0 0 20 20" fill="currentColor" className="w-4 h-4">
              <path
                fillRule="evenodd"
                d="M1 8a2 2 0 012-2h.93a2 2 0 001.664-.89l.812-1.22A2 2 0 018.07 3h3.86a2 2 0 011.664.89l.812 1.22A2 2 0 0016.07 6H17a2 2 0 012 2v7a2 2 0 01-2 2H3a2 2 0 01-2-2V8zm13.5 3a4.5 4.5 0 11-9 0 4.5 4.5 0 019 0zM10 14a3 3 0 100-6 3 3 0 000 6z"
                clipRule="evenodd"
              />
            </svg>
          </button>
        )}

        {/* Summit toggle — only shown when track-summary surfaced any summits/passes. */}
        {hasSummarySummitPois && (
          <button
            onClick={() => setShowSummits(p => !p)}
            className={mapToolbarButtonClass(showSummits)}
            aria-pressed={showSummits}
            title={showSummits ? t('trackMap.hideSummits') : t('trackMap.showSummits')}
          >
            <Mountain className="w-4 h-4" aria-hidden="true" />
          </button>
        )}

        {/* Metric colorization dropdown */}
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
      </div>

      {/* Legend top-right (below NavigationControl) */}
      <MapColorLegend scale={metricColoring.scale} />

      {/* Scale legend — shown when a scale pin is active. Positioned bottom-right
          (matching route-planner convention from ScaleLegend.tsx). */}
      <ScaleLegend kind={scaleHighlight ?? null} hasUnknownVf={hasUnknownVf} />
    </div>
  )
}
