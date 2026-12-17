import { useFullscreenMapInteractions } from './mapFullscreen/useFullscreenMapInteractions'
import { useFullscreenOverlays } from './mapFullscreen/useFullscreenOverlays'
import { useFullscreenMapState, useFullscreenMapLifecycle } from './mapFullscreen/useFullscreenMap'
import { useFullscreenChart } from './mapFullscreen/useFullscreenChart'
export { buildAllStreams, buildChartData } from './mapFullscreen/chartData'
import { useEffect, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useMetricColoring } from './activity/useMetricColoring'
import MapColorDropdown from './activity/MapColorDropdown'
import MapColorLegend from './activity/MapColorLegend'
import { useEscapeKey } from '@/hooks/useEscapeKey'
import 'maplibre-gl/dist/maplibre-gl.css'
import { useQuery } from '@tanstack/react-query'
import { fetchActivityTrack } from '@/api/activities'
import type { StreamPoint, GeoTag } from '@/api/types'
import { Mountain } from 'lucide-react'
import ColorPicker from '@/components/ColorPicker'
import { loadDefaultBaseStyle } from '@/lib/mapDefaults'
import { useBaseMapStyle } from '@/hooks/useBaseMapStyle'
import type { ZoomRange } from '@/components/ActivityCharts'
import { distanceInputUnit } from '@/lib/units'
import { useUnitFormatters } from '@/lib/useUnitFormatters'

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

  useFullscreenMapLifecycle(mapState, {
    streams,
    coordinates,
    sportColor,
    resolvedStyle,
    resolvedStyleKey,
    t,
    formatElevation,
  })

  const {
    positionedPhotos,
    showPhotos,
    setShowPhotos,
    showSummits,
    setShowSummits,
    showHeatmap,
    setShowHeatmap,
    heatmapColor,
    handleHeatmapColorChange,
  } = useFullscreenOverlays({ mapState, activityId, geoTags, resolvedBaseLayer, baseFlavor, unitOptions })

  const { moveMarker, highlightMapSegment, clearMapHighlight } = useFullscreenMapInteractions(
    mapRef,
    streams,
    coordinates,
  )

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
