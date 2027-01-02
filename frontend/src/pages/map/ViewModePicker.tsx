import { useState, type ReactNode, type Ref, type RefObject } from 'react'
import { useTranslation } from 'react-i18next'
import type { TerraIncognitaCoverage } from '@/api/terraIncognita'
import { RowMenu } from '@/components/map/RowMenu'
import { type ViewMode, VIEW_MODES } from '@/lib/mapFilterState'
import { fmtNumber } from '@/lib/format'

/** What the map shows: one of the own views, or the heatmap as others see it. */
export type MapView = ViewMode | 'shared'

interface ViewChoiceProps {
  view: MapView
  onSelect: (view: MapView) => void
}

interface ViewModePickerProps extends ViewChoiceProps {
  viewModeGroupRef: RefObject<HTMLDivElement | null>
  /** Whether the views are a menu in the row of the layers instead. */
  collapsed: boolean
  isMapTilesLoading: boolean
  terraIncognitaFetching?: boolean
  terraIncognitaData?: TerraIncognitaCoverage
  /** What the map shows right now, or why it cannot show it. */
  notice?: string | null
  /** Further controls above the view modes. */
  children?: ReactNode
}

/** Whether the focus was on the view that is shown, in buttons or a menu that are gone now, or nowhere. */
export function focusLost(group: RefObject<HTMLElement | null>) {
  const focused = document.activeElement
  return !focused || focused === document.body || !!group.current?.contains(focused)
}

/** Puts the focus on the view that is shown, where the pressed button went away with its map. */
export function focusView(group: RefObject<HTMLElement | null>, menu: RefObject<HTMLElement | null>) {
  const button = menu.current ?? group.current?.querySelector<HTMLElement>('[aria-pressed=true]')
  button?.focus({ preventScroll: true })
}

function useViewLabels(): Record<MapView, string> {
  const { t } = useTranslation()
  return {
    off: t('map.viewModes.off'),
    tracks: t('map.viewModes.tracks'),
    heatmap: t('map.viewModes.heatmap'),
    shared: t('map.viewModes.heatmapShared'),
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
      {(['off', 'tracks', 'heatmap', 'shared', 'terra_incognita'] as const).map(choice => (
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

/** Which of the two heatmaps is shown, as dots below the name. */
function HeatmapDots({ shared }: { shared: boolean }) {
  const { t } = useTranslation()
  return (
    <>
      <span aria-hidden className="absolute inset-x-0 bottom-0.5 flex justify-center gap-[3px]">
        {[false, true].map(dot => (
          <span key={String(dot)} className={`size-1 rounded-full bg-current ${dot === shared ? '' : 'opacity-40'}`} />
        ))}
      </span>
      <span className="sr-only">, </span>
      <span className="sr-only">{t(shared ? 'map.sharedView.stateShared' : 'map.sharedView.stateOwn')}</span>
    </>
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
  notice,
  children,
}: ViewModePickerProps) {
  const { t } = useTranslation()
  const labels = useViewLabels()
  const active: ViewMode = view === 'shared' ? 'heatmap' : view
  return (
    <div
      className={`absolute ${collapsed ? 'bottom-[calc(var(--map-controls-bottom,1rem)+var(--map-layer-row-height,1.75rem)+0.375rem)]' : 'bottom-[var(--map-controls-bottom,1rem)]'} inset-x-4 z-10 flex flex-col items-center gap-1.5 pointer-events-none`}
    >
      {/* Loading indicator */}
      {(isMapTilesLoading || (view === 'terra_incognita' && terraIncognitaFetching)) && (
        <div className="flex items-center justify-center gap-2 px-3 py-1.5 rounded-lg bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm border border-neutral-300 dark:border-neutral-600 shadow-md pointer-events-none">
          <div className="w-3 h-3 rounded-full border-2 border-neutral-300 dark:border-neutral-600 border-t-orange-500 animate-spin flex-shrink-0" />
          <span className="text-xs font-medium text-neutral-700 dark:text-neutral-200 whitespace-nowrap">
            {active === 'tracks' && t('map.loading.tracks')}
            {active === 'heatmap' && t('map.loading.heatmap')}
            {active === 'terra_incognita' && t('map.loading.terraIncognita')}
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

      <div role="status" className="max-w-full">
        {notice && (
          <p className="rounded-lg bg-neutral-800/90 px-3 py-1.5 text-center text-xs font-medium text-white shadow-md dark:bg-neutral-100/95 dark:text-neutral-900">
            {notice}
          </p>
        )}
      </div>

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
            aria-pressed={active === mode}
            title={mode === 'heatmap' && active === mode ? t('map.sharedView.switch') : undefined}
            onClick={() => onSelect(mode === 'heatmap' && view === 'heatmap' ? 'shared' : mode)}
            className={`relative px-2.5 py-1 text-xs font-medium transition-colors cursor-pointer ${
              active === mode
                ? mode === 'off'
                  ? 'bg-neutral-500 text-white'
                  : 'bg-accent-DEFAULT text-white'
                : 'text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-700'
            }`}
          >
            {mode === 'heatmap' && active === mode ? (
              <>
                <span className="relative -top-0.5">{labels[mode]}</span>
                <HeatmapDots shared={view === 'shared'} />
              </>
            ) : (
              labels[mode]
            )}
          </button>
        ))}
      </div>
    </div>
  )
}
