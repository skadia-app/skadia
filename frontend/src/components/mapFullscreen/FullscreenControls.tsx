import { useTranslation } from 'react-i18next'
import { Mountain } from 'lucide-react'
import { MapLayerRow } from '@/components/MapLayerGroups'
import { MapLayerLabel } from '@/components/MapLayerLabel'
import ColorPicker from '@/components/ColorPicker'
import MapColorDropdown from '../activity/MapColorDropdown'
import MapColorLegend from '../activity/MapColorLegend'
import type { useMetricColoring } from '../activity/useMetricColoring'
import type { useFullscreenOverlays } from './useFullscreenOverlays'
import type { useFullscreenChart } from './useFullscreenChart'
import type { StreamPoint, GeoTag } from '@/api/types'
import type { MapLayer } from '@/api/mapLayers'
import { distanceInputUnit } from '@/lib/units'
import { useUnitFormatters } from '@/lib/useUnitFormatters'

interface MapControlsProps {
  base: MapLayer[]
  baseStyle: string
  setBaseStyle: (key: string) => void
  overlays: ReturnType<typeof useFullscreenOverlays>
  metricColoring: ReturnType<typeof useMetricColoring>
  hasGps: boolean
  streams: StreamPoint[]
  sportType: string
  subType?: string | null
  geoTags?: GeoTag[]
  onClose: () => void
}

export function FullscreenMapControls({
  base,
  baseStyle,
  setBaseStyle,
  overlays,
  metricColoring,
  hasGps,
  streams,
  sportType,
  subType,
  geoTags,
  onClose,
}: MapControlsProps) {
  const { t } = useTranslation()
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
  } = overlays
  return (
    <>
      {/* Base-style tabs and heatmap */}
      <div className="absolute top-3 left-3 z-10 flex items-center gap-1.5 flex-wrap">
        <div className="flex items-center gap-0.5 bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm rounded-lg shadow-md p-0.5">
          <MapLayerRow layers={base}>
            {l => (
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
                <MapLayerLabel layer={l} />
              </button>
            )}
          </MapLayerRow>
        </div>
        <div className="flex items-center gap-1 bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm rounded-lg shadow-md px-2 py-1">
          <button
            onClick={() => setShowHeatmap(v => !v)}
            title={showHeatmap ? t('components.mapFullscreen.hideHeatmap') : t('components.mapFullscreen.showHeatmap')}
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
    </>
  )
}

export function FullscreenChartPanel({ chart }: { chart: ReturnType<typeof useFullscreenChart> }) {
  const { t } = useTranslation()
  const { options: unitOptions } = useUnitFormatters()
  const { chartContainerRef, xMode, isZoomed, handleResetZoom, switchXMode } = chart
  return (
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
  )
}
