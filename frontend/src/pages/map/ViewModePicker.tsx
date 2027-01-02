import { useState, type ReactNode, type Ref, type RefObject } from 'react'
import { useTranslation } from 'react-i18next'
import type { TerraIncognitaCoverage } from '@/api/terraIncognita'
import { RowMenu } from '@/components/map/RowMenu'
import { type ViewMode, VIEW_MODES } from '@/lib/mapFilterState'
import { fmtNumber } from '@/lib/format'

interface ViewChoiceProps {
  view: ViewMode
  onSelect: (view: ViewMode) => void
}

interface ViewModePickerProps extends ViewChoiceProps {
  viewModeGroupRef: RefObject<HTMLDivElement | null>
  /** Whether the views are a menu in the row of the layers instead. */
  collapsed: boolean
  isMapTilesLoading: boolean
  terraIncognitaFetching?: boolean
  terraIncognitaData?: TerraIncognitaCoverage
  /** Further controls above the view modes. */
  children?: ReactNode
}

function useViewLabels(): Record<ViewMode, string> {
  const { t } = useTranslation()
  return {
    off: t('map.viewModes.off'),
    tracks: t('map.viewModes.tracks'),
    heatmap: t('map.viewModes.heatmap'),
    terra_incognita: t('map.viewModes.terraIncognitaShort'),
  }
}

/** The views as a menu, for a map that is too narrow for the buttons. */
export function ViewModeMenu({ view, onSelect, buttonRef }: ViewChoiceProps & { buttonRef?: Ref<HTMLButtonElement> }) {
  const { t } = useTranslation()
  const labels = useViewLabels()
  const [open, setOpen] = useState(false)
  return (
    <RowMenu
      title={t('map.viewModes.label')}
      open={open}
      onOpenChange={setOpen}
      buttonRef={buttonRef}
      label={<span className="truncate">{labels[view]}</span>}
    >
      {VIEW_MODES.map(choice => (
        <button
          key={choice}
          type="button"
          aria-pressed={view === choice}
          onClick={() => {
            setOpen(false)
            onSelect(choice)
          }}
          className={`w-full cursor-pointer px-3 py-1.5 text-left text-xs font-medium transition-colors ${
            view === choice
              ? 'bg-accent-DEFAULT text-white'
              : 'text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-700'
          }`}
        >
          {labels[choice]}
        </button>
      ))}
    </RowMenu>
  )
}

export function ViewModePicker({
  viewModeGroupRef,
  collapsed,
  view,
  onSelect,
  isMapTilesLoading,
  terraIncognitaFetching = false,
  terraIncognitaData,
  children,
}: ViewModePickerProps) {
  const { t } = useTranslation()
  const labels = useViewLabels()
  return (
    <div
      className={`absolute ${collapsed ? 'bottom-[calc(var(--map-controls-bottom,1rem)+var(--map-layer-row-height,1.75rem)+0.375rem)]' : 'bottom-[var(--map-controls-bottom,1rem)]'} inset-x-4 z-10 flex flex-col items-center gap-1.5 pointer-events-none`}
    >
      {/* Loading indicator */}
      {(isMapTilesLoading || (view === 'terra_incognita' && terraIncognitaFetching)) && (
        <div className="flex items-center justify-center gap-2 px-3 py-1.5 rounded-lg bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm border border-neutral-300 dark:border-neutral-600 shadow-md pointer-events-none">
          <div className="w-3 h-3 rounded-full border-2 border-neutral-300 dark:border-neutral-600 border-t-orange-500 animate-spin flex-shrink-0" />
          <span className="text-xs font-medium text-neutral-700 dark:text-neutral-200 whitespace-nowrap">
            {view === 'tracks' && t('map.loading.tracks')}
            {view === 'heatmap' && t('map.loading.heatmap')}
            {view === 'terra_incognita' && t('map.loading.terraIncognita')}
            <span className="inline-flex gap-px ml-0.5">
              <span className="animate-[bounce_1.2s_ease-in-out_0s_infinite]">.</span>
              <span className="animate-[bounce_1.2s_ease-in-out_0.2s_infinite]">.</span>
              <span className="animate-[bounce_1.2s_ease-in-out_0.4s_infinite]">.</span>
            </span>
          </span>
        </div>
      )}

      {/* Terra Incognita area badge */}
      {view === 'terra_incognita' && terraIncognitaData && !isMapTilesLoading && !terraIncognitaFetching && (
        <div className="flex justify-center px-3 py-1.5 rounded-lg bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm border border-neutral-300 dark:border-neutral-600 shadow-md">
          <span className="text-xs font-medium text-neutral-700 dark:text-neutral-200 whitespace-nowrap">
            {t('map.terraIncognitaDiscovered', { area: fmtNumber(terraIncognitaData.area_km2, 1) })}
          </span>
        </div>
      )}

      {children}

      {/* View mode group. Collapsed, it is only measured, at its full width. */}
      <div
        ref={viewModeGroupRef}
        aria-hidden={collapsed || undefined}
        className={`flex justify-center rounded-lg overflow-hidden border border-neutral-300 dark:border-neutral-600 bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm shadow-md ${
          collapsed ? 'invisible absolute bottom-0 left-1/2 w-max -translate-x-1/2' : 'pointer-events-auto max-w-full'
        }`}
      >
        {VIEW_MODES.map(mode => (
          <button
            key={mode}
            type="button"
            aria-pressed={view === mode}
            onClick={() => onSelect(mode)}
            className={`px-2.5 py-1 text-xs font-medium transition-colors cursor-pointer ${
              view === mode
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
