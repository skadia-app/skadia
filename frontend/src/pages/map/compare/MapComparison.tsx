import { flushSync } from 'react-dom'
import { useState, useEffect, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import { SlidersHorizontal, X } from 'lucide-react'
import type { UseBaseMapStyleResult } from '@/hooks/useBaseMapStyle'
import type { ViewMode, MapFilterState } from '@/lib/mapFilterState'
import { baseMapChoices } from '@/lib/baseMapChoices'
import { resolveBaseMapLayer } from '@/lib/mapDefaults'
import { displayMapLayerName } from '@/lib/i18nDisplay'
import { fmtDate } from '@/lib/format'
import { useAccountToday } from '@/providers/UserProvider'
import { initialComparison, effectiveFilters, type Camera, type Side, type Selection } from './comparison'
import { CompareSettings } from './CompareSettings'
import { CompareMaps } from './CompareMaps'

interface Props {
  camera: Camera
  userId: string
  catalog: UseBaseMapStyleResult
  mode: ViewMode
  filters: MapFilterState
  close: () => void
}
const date = (v: string) => fmtDate(v, { dateStyle: 'short' }, 'UTC')
function SelectionLabel({ choice }: { choice: Selection }) {
  const { t } = useTranslation()
  const f = effectiveFilters(choice)
  const dates = f ? [f.dateFrom, f.dateTo].map(d => (d ? date(d) : '…')).join(' – ') : ''
  const range = choice.year !== undefined && !choice.custom ? choice.year : dates
  const info = !f
    ? t('map.compare.invalid')
    : [t('map.viewModes.' + choice.mode), f.opacity === 0 ? '0%' : '', f.dateFrom || f.dateTo ? range : '']
        .filter(Boolean)
        .join(' · ')
  return info
}

export function MapComparison({ camera, userId, catalog, mode, filters, close }: Props) {
  const { t } = useTranslation()
  const today = useAccountToday()
  const [state, set] = useState(() => initialComparison(catalog.selectedKey, catalog.baseLayers, mode, filters, today))
  const [periods, setPeriods] = useState(false)
  const [panel, open] = useState<Side | null>(null)
  const exit = useRef<HTMLButtonElement>(null)
  useEffect(() => {
    exit.current?.focus({ preventScroll: true })
  }, [])
  useEffect(() => {
    const key = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !panel && !e.defaultPrevented && !document.querySelector('[aria-modal=true]')) {
        e.preventDefault()
        close()
      }
    }
    document.addEventListener('keydown', key)
    const hide = () => flushSync(close)
    window.addEventListener('pagehide', hide)
    return () => {
      document.removeEventListener('keydown', key)
      window.removeEventListener('pagehide', hide)
    }
  }, [panel, close])
  const base = (side: Side) => {
    const key = periods ? state.periods.base : state.maps[side]
    return key ? (resolveBaseMapLayer(catalog.baseLayers, key)?.key ?? '') : ''
  }
  const data = (side: Side) => (periods ? state.periods[side] : state.maps.shared)
  function button(side: Side) {
    const key = base(side)
    const layer = catalog.baseLayers.find(l => l.key === key)
    return (
      <button
        type="button"
        aria-haspopup="dialog"
        onClick={() => open(side)}
        className="flex min-h-12 min-w-0 cursor-pointer items-center gap-2 rounded-lg border border-neutral-200 bg-white/95 px-3 py-1.5 text-left text-sm text-neutral-900 shadow-md dark:border-neutral-700 dark:bg-neutral-800/95 dark:text-neutral-100"
      >
        <span className="min-w-0">
          <span className="sr-only">{t('map.compare.' + side)} </span>
          <span className="block truncate font-semibold">
            {layer ? displayMapLayerName(layer, t) : t('map.compare.choose')}
          </span>
          {key && (
            <span className="block text-xs text-neutral-600 dark:text-neutral-300">
              <SelectionLabel choice={data(side)} />
            </span>
          )}
        </span>
        <SlidersHorizontal aria-hidden size={15} className="shrink-0" />
      </button>
    )
  }
  return (
    <div className="absolute inset-0 z-20 flex flex-col bg-white dark:bg-neutral-900">
      <div className="flex items-center justify-between gap-1 px-2 py-1">
        <div className="flex rounded-lg bg-neutral-100 p-1 text-xs font-medium dark:bg-neutral-800 sm:text-sm">
          {([false, true] as const).map(v => (
            <button
              type="button"
              key={String(v)}
              aria-pressed={periods === v}
              onClick={() => setPeriods(v)}
              className="cursor-pointer rounded-md px-2 py-2 text-neutral-600 aria-pressed:bg-white aria-pressed:text-neutral-950 aria-pressed:shadow-sm dark:text-neutral-300 dark:aria-pressed:bg-neutral-700 dark:aria-pressed:text-white"
            >
              {t(v ? 'map.compare.periods' : 'map.compare.maps')}
            </button>
          ))}
        </div>
        <button
          ref={exit}
          type="button"
          title={t('map.compare.close')}
          aria-label={t('map.compare.close')}
          onClick={close}
          className="flex size-11 shrink-0 cursor-pointer items-center justify-center rounded-lg hover:bg-neutral-100 dark:hover:bg-neutral-800"
        >
          <X size={20} />
        </button>
      </div>
      <div className="relative flex min-h-0 flex-1 flex-col">
        <CompareMaps
          camera={camera}
          userId={userId}
          base={base('left')}
          other={periods ? null : base('right')}
          left={data('left')}
          right={data('right')}
          choose={() => open('right')}
        />
        <div className="pointer-events-none absolute inset-x-2 top-2 flex justify-between gap-2 [&>button]:pointer-events-auto [&>button]:max-w-[49%]">
          {button('left')}
          {button('right')}
        </div>
      </div>
      {panel && (
        <CompareSettings
          side={panel}
          choices={baseMapChoices(catalog.baseLayers, catalog.disabledLayers)}
          base={base(panel)}
          value={data(panel)}
          close={() => open(null)}
          setBase={key =>
            set(prev =>
              periods
                ? { ...prev, periods: { ...prev.periods, base: key } }
                : { ...prev, maps: { ...prev.maps, [panel]: key } },
            )
          }
          change={(value: Selection) =>
            set(prev =>
              periods
                ? { ...prev, periods: { ...prev.periods, [panel]: value } }
                : { ...prev, maps: { ...prev.maps, shared: value } },
            )
          }
        />
      )}
    </div>
  )
}
