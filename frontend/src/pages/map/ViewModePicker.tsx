import { useTranslation } from 'react-i18next'
import type { TerraIncognitaCoverage } from '@/api/terraIncognita'
import type { ReactNode, RefObject } from 'react'
import { type ViewMode, VIEW_MODES } from '@/lib/mapFilterState'
import { fmtNumber } from '@/lib/format'

interface ViewModePickerProps {
  viewModeGroupRef: RefObject<HTMLDivElement | null>
  /** Whether the layer buttons take the lower edge of the map. */
  raised: boolean
  viewMode: ViewMode
  setViewMode: (mode: ViewMode) => void
  isMapTilesLoading: boolean
  terraIncognitaFetching: boolean
  terraIncognitaData?: TerraIncognitaCoverage
  /** Further controls above the view modes. */
  children?: ReactNode
}

export function ViewModePicker({
  viewModeGroupRef,
  raised,
  viewMode,
  setViewMode,
  isMapTilesLoading,
  terraIncognitaFetching,
  terraIncognitaData,
  children,
}: ViewModePickerProps) {
  const { t } = useTranslation()
  const labels: Record<ViewMode, string> = {
    off: t('map.viewModes.off'),
    tracks: t('map.viewModes.tracks'),
    heatmap: t('map.viewModes.heatmap'),
    terra_incognita: t('map.viewModes.terraIncognitaShort'),
  }
  return (
    <div
      className={`absolute ${raised ? 'bottom-[calc(var(--map-controls-bottom,1rem)+max(2.25rem,calc(var(--map-layer-row-height,0px)+8px)))]' : 'bottom-[var(--map-controls-bottom,1rem)]'} inset-x-4 z-10 flex flex-col items-center gap-1.5 pointer-events-none`}
    >
      {/* Loading indicator */}
      {(isMapTilesLoading || (viewMode === 'terra_incognita' && terraIncognitaFetching)) && (
        <div className="flex items-center justify-center gap-2 px-3 py-1.5 rounded-lg bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm border border-neutral-300 dark:border-neutral-600 shadow-md pointer-events-none">
          <div className="w-3 h-3 rounded-full border-2 border-neutral-300 dark:border-neutral-600 border-t-orange-500 animate-spin flex-shrink-0" />
          <span className="text-xs font-medium text-neutral-700 dark:text-neutral-200 whitespace-nowrap">
            {viewMode === 'tracks' && t('map.loading.tracks')}
            {viewMode === 'heatmap' && t('map.loading.heatmap')}
            {viewMode === 'terra_incognita' && t('map.loading.terraIncognita')}
            <span className="inline-flex gap-px ml-0.5">
              <span className="animate-[bounce_1.2s_ease-in-out_0s_infinite]">.</span>
              <span className="animate-[bounce_1.2s_ease-in-out_0.2s_infinite]">.</span>
              <span className="animate-[bounce_1.2s_ease-in-out_0.4s_infinite]">.</span>
            </span>
          </span>
        </div>
      )}

      {/* Terra Incognita area badge */}
      {viewMode === 'terra_incognita' && terraIncognitaData && !isMapTilesLoading && !terraIncognitaFetching && (
        <div className="flex justify-center px-3 py-1.5 rounded-lg bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm border border-neutral-300 dark:border-neutral-600 shadow-md">
          <span className="text-xs font-medium text-neutral-700 dark:text-neutral-200 whitespace-nowrap">
            {t('map.terraIncognitaDiscovered', { area: fmtNumber(terraIncognitaData.area_km2, 1) })}
          </span>
        </div>
      )}

      {children}

      {/* View mode group */}
      <div
        ref={viewModeGroupRef}
        className="pointer-events-auto flex max-w-full flex-wrap justify-center rounded-lg overflow-hidden border border-neutral-300 dark:border-neutral-600 bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm shadow-md"
      >
        {VIEW_MODES.map(mode => (
          <button
            key={mode}
            onClick={() => setViewMode(mode)}
            className={`px-2.5 py-1 text-xs font-medium transition-colors cursor-pointer ${
              viewMode === mode
                ? mode === 'off'
                  ? 'bg-neutral-500 text-white'
                  : 'bg-accent-DEFAULT text-white'
                : 'text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-700'
            }`}
          >
            {labels[mode]}
          </button>
        ))}
      </div>
    </div>
  )
}
