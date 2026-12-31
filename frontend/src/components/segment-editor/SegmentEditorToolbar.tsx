import { useTranslation } from 'react-i18next'
import { X } from 'lucide-react'
import ColorPicker from '@/components/ColorPicker'
import { MapLayerRow } from '@/components/MapLayerGroups'
import { MapLayerLabel } from '@/components/MapLayerLabel'
import { cn } from '@/lib/utils'
import type { SegmentEditorModalProps } from '../SegmentEditorModal'
import type { useSegmentEditorMap } from './useSegmentEditorMap'

interface SegmentEditorToolbarProps {
  mode: SegmentEditorModalProps['mode'] | 'course'
  map: Pick<
    ReturnType<typeof useSegmentEditorMap>,
    | 'supportedBase'
    | 'selectedKey'
    | 'setMapStyle'
    | 'heatmapOn'
    | 'setHeatmapOn'
    | 'heatmapColor'
    | 'changeHeatmapColor'
  >
  onClose: () => void
}

/** On a phone, what appears at the end of the scrolling row would lie outside of the screen. */
function scrollIntoRow(element: HTMLElement | null) {
  element?.scrollIntoView?.({ block: 'nearest', inline: 'nearest' })
}

export function SegmentEditorToolbar({ mode, map, onClose }: SegmentEditorToolbarProps) {
  const { t } = useTranslation()
  const { supportedBase, selectedKey, setMapStyle, heatmapOn, setHeatmapOn, heatmapColor, changeHeatmapColor } = map
  return (
    <div className="flex items-center gap-2 compact:flex-wrap compact:gap-y-1 low:flex-nowrap border-b border-neutral-200 dark:border-neutral-800 bg-neutral-50 dark:bg-neutral-900 px-4 py-2.5 compact:pl-3 compact:pr-1 compact:py-1 text-sm">
      <h2 className="shrink-0 font-semibold text-neutral-900 dark:text-neutral-100">
        {t(`segmentEditor.titles.${mode}`)}
      </h2>
      <div className="flex-1" />

      {/* On a phone the choice of the map has a row of its own, which scrolls sideways. */}
      <div className="flex min-w-0 items-center compact:order-last compact:basis-full compact:overflow-x-auto compact:pb-1 low:order-none low:basis-auto low:pb-0">
        {/* B1 — Map-Style toggles: genuine segmented control */}
        <div className="flex min-w-0 flex-wrap items-center gap-0.5 rounded-lg bg-neutral-100 dark:bg-neutral-800 p-1 compact:shrink-0 compact:flex-nowrap compact:py-0">
          <MapLayerRow layers={supportedBase}>
            {l => (
              <button
                key={l.key}
                type="button"
                onClick={() => setMapStyle(l.key)}
                className={cn(
                  'rounded-md px-2.5 py-1 text-xs font-medium transition-colors',
                  selectedKey === l.key
                    ? 'bg-white dark:bg-neutral-700 shadow-sm text-neutral-900 dark:text-neutral-100'
                    : 'text-neutral-600 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-100',
                )}
              >
                <MapLayerLabel layer={l} />
              </button>
            )}
          </MapLayerRow>
        </div>

        {/* B3 — Heatmap toggle: visually separated from basemap group */}
        <div className="ml-3 flex items-center gap-1.5 border-l border-neutral-200 dark:border-neutral-700 pl-3 compact:shrink-0">
          <button
            type="button"
            onClick={() => setHeatmapOn(on => !on)}
            aria-pressed={heatmapOn}
            className={cn(
              'rounded-md px-2.5 py-1 text-xs font-medium transition-colors',
              heatmapOn
                ? 'bg-accent-DEFAULT/10 text-accent-DEFAULT dark:text-accent-400 ring-1 ring-accent-DEFAULT/30'
                : 'text-neutral-600 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-100 hover:bg-neutral-100 dark:hover:bg-neutral-800',
            )}
          >
            {t('segmentEditor.map.heatmap')}
          </button>
          {heatmapOn && (
            <span ref={scrollIntoRow} className="flex">
              <ColorPicker label={t('map.filters.heatmapColor')} value={heatmapColor} onChange={changeHeatmapColor} />
            </span>
          )}
        </div>
      </div>

      {/* B2 — Close-X: plain icon-button, separated from toggles */}
      <button
        type="button"
        onClick={onClose}
        aria-label={t('common.close')}
        className="ml-2 flex items-center justify-center rounded-md p-1.5 text-neutral-500 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 hover:text-neutral-900 dark:hover:text-white transition-colors"
      >
        <X className="h-4 w-4" aria-hidden="true" />
      </button>
    </div>
  )
}
