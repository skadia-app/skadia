import { FullscreenMapControls, FullscreenChartPanel } from './mapFullscreen/FullscreenControls'
import { useFullscreenMapInteractions } from './mapFullscreen/useFullscreenMapInteractions'
import { useFullscreenOverlays } from './mapFullscreen/useFullscreenOverlays'
import { useFullscreenMapState, useFullscreenMapLifecycle } from './mapFullscreen/useFullscreenMap'
import { useFullscreenChart } from './mapFullscreen/useFullscreenChart'
import { useEffect, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useMetricColoring } from './activity/useMetricColoring'
import { useEscapeKey } from '@/hooks/useEscapeKey'
import 'maplibre-gl/dist/maplibre-gl.css'
import { useQuery } from '@tanstack/react-query'
import { fetchActivityTrack } from '@/api/activities'
import type { StreamPoint, GeoTag } from '@/api/types'
import { loadDefaultBaseStyle } from '@/lib/mapDefaults'
import { useBaseMapStyle } from '@/hooks/useBaseMapStyle'
import type { ZoomRange } from '@/components/ActivityCharts'
import { useUnitFormatters } from '@/lib/useUnitFormatters'

export { buildAllStreams, buildChartData } from './mapFullscreen/chartData'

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

  const [zoomRange, setZoomRange] = useState<ZoomRange | null>(null)

  const [baseStyle, setBaseStyle] = useState<string>(loadDefaultBaseStyle)
  const {
    baseLayers: base,
    style: resolvedStyle,
    styleKey: resolvedStyleKey,
    isLoading: baseStyleLoading,
    layer: resolvedBaseLayer,
    flavor: baseFlavor,
  } = useBaseMapStyle({ selectedKey: baseStyle })
  // Sync baseStyle to DB reality once loaded: if the persisted key is no longer
  // in base (admin disabled it), fall back to base[0].
  useEffect(() => {
    if (!baseStyleLoading && base.length > 0 && !base.find(l => l.key === baseStyle)) {
      setBaseStyle(base[0].key)
    }
  }, [baseStyleLoading, base, baseStyle])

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

  const mapState = useFullscreenMapState()
  const { mapContainerRef, mapRef, mapInstance, styleVersion } = mapState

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

  const applyCameraFit = useFullscreenMapLifecycle(mapState, {
    streams,
    coordinates,
    sportColor,
    resolvedStyle,
    resolvedStyleKey,
    t,
    formatElevation,
  })

  const overlays = useFullscreenOverlays({ mapState, activityId, geoTags, resolvedBaseLayer, baseFlavor, unitOptions })

  const { moveMarker, highlightMapSegment, clearMapHighlight } = useFullscreenMapInteractions(
    mapRef,
    streams,
    coordinates,
    applyCameraFit,
  )

  const chart = useFullscreenChart({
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

        <FullscreenMapControls
          base={base}
          baseStyle={baseStyle}
          setBaseStyle={setBaseStyle}
          overlays={overlays}
          metricColoring={metricColoring}
          hasGps={hasGps}
          streams={streams}
          sportType={sportType}
          subType={subType}
          geoTags={geoTags}
          onClose={onClose}
        />
      </div>

      <FullscreenChartPanel chart={chart} />
    </div>
  )
}
