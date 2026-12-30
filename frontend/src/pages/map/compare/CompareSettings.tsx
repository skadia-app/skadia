import { useTranslation } from 'react-i18next'
import { useLayoutEffect, useRef, useState } from 'react'
import { Check, ChevronDown, SlidersHorizontal } from 'lucide-react'
import { ActivityFilters } from '@/components/map/ActivityFilters'
import { useDialogFocus } from '@/hooks/useDialogFocus'
import type { BaseMapChoice } from '@/lib/baseMapChoices'
import { mapLayerPickerText } from '@/lib/i18nDisplay'
import { effectiveFilters, resetSelection, type Selection, type Side } from './comparison'

const input =
  'block min-h-11 min-w-0 w-full rounded-lg border border-neutral-300 bg-white px-2 py-2 text-base sm:text-sm text-neutral-900 focus:ring-2 focus:ring-accent-DEFAULT dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-100'
type Props = {
  side: Side
  choices: BaseMapChoice[]
  base: string
  setBase: (key: string) => void
  value: Selection
  change: (value: Selection) => void
  close: () => void
}

function Dates({ value, change }: Pick<Props, 'value' | 'change'>) {
  const { t } = useTranslation()
  const { year, custom, filters } = value
  return (
    <div className="space-y-2">
      {year !== undefined && (
        <div className={custom ? '' : 'grid grid-cols-[minmax(0,1fr)_6.5rem] items-end gap-2'}>
          <label className="block min-w-0 space-y-1">
            <span>{t('map.compare.time')}</span>
            <select
              className={input}
              value={custom ? 'custom' : 'year'}
              onChange={e => {
                const range = effectiveFilters(value)
                change({
                  ...value,
                  custom: e.target.value === 'custom',
                  filters: range ?? { ...filters, dateFrom: '', dateTo: '' },
                })
              }}
            >
              <option value="year">{t('map.compare.year')}</option>
              <option value="custom">{t('map.compare.custom')}</option>
            </select>
          </label>
          {!custom && (
            <input
              type="number"
              inputMode="numeric"
              className={input}
              min="1000"
              max="9999"
              aria-label={t('map.compare.year')}
              value={year}
              onChange={e => change({ ...value, year: e.target.value })}
            />
          )}
        </div>
      )}
      {(year === undefined || custom) && (
        <div className="grid grid-cols-[repeat(auto-fit,minmax(min(100%,9.5rem),1fr))] gap-2">
          {(['dateFrom', 'dateTo'] as const).map(field => (
            <label className="min-w-0" key={field}>
              {t(field === 'dateFrom' ? 'map.compare.from' : 'map.compare.to')}
              <input
                type="date"
                className={input}
                value={filters[field]}
                onChange={e => change({ ...value, filters: { ...filters, [field]: e.target.value } })}
              />
            </label>
          ))}
        </div>
      )}
      {!effectiveFilters(value) && (
        <p role="alert" className="text-sm text-red-700 dark:text-red-300">
          {t('map.compare.invalid')}
        </p>
      )}
    </div>
  )
}

export function CompareSettings({ side, choices, base, setBase, value, change, close }: Props) {
  const { t } = useTranslation()
  const { panelRef, handleKeyDown, handleFocus } = useDialogFocus(close)
  const [expanded, setExpanded] = useState(false)
  const controls = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    // In landscape the disclosure can be the last visible row.
    const scroller = controls.current
    if (scroller) scroller.scrollTop = expanded ? (scroller.firstElementChild?.clientHeight ?? 0) : 0
  }, [expanded])
  const periods = value.year !== undefined
  const title = t('map.compare.' + side)
  return (
    <div className="absolute inset-0 z-30" role="dialog" aria-modal="true" aria-label={title} onFocus={handleFocus}>
      <div className="absolute inset-0 bg-black/15" onClick={close} />
      <div
        ref={panelRef}
        tabIndex={-1}
        onKeyDown={handleKeyDown}
        className={
          'absolute inset-x-0 bottom-0 flex max-h-[calc(100%-1rem)] flex-col rounded-t-2xl bg-white pb-[env(safe-area-inset-bottom)] text-neutral-900 shadow-xl dark:bg-neutral-900 dark:text-white min-[540px]:inset-auto min-[540px]:top-2 min-[540px]:w-88 min-[540px]:rounded-xl min-[540px]:border min-[540px]:border-neutral-200 min-[540px]:pb-0 dark:min-[540px]:border-neutral-700 ' +
          (side === 'left' ? 'min-[540px]:left-2' : 'min-[540px]:right-2')
        }
      >
        <div className="flex items-center justify-between border-b border-neutral-200 px-4 py-2 dark:border-neutral-700">
          <h2 className="flex items-center gap-2 text-base font-semibold">
            <span aria-hidden="true" className="flex h-4 w-5 overflow-hidden rounded border border-current">
              <span className={'w-1/2 bg-current ' + (side === 'right' ? 'ml-auto' : '')} />
            </span>
            {title}
          </h2>
          <button
            type="button"
            className="flex min-h-10 cursor-pointer items-center gap-1.5 rounded-lg bg-accent-DEFAULT px-3 text-sm font-medium text-white hover:bg-accent-600"
            onClick={close}
          >
            <Check size={16} aria-hidden="true" />
            {t('map.compare.done')}
          </button>
        </div>
        <div ref={controls} className="overflow-y-auto overscroll-contain scroll-pt-12 text-xs font-medium">
          <div className="space-y-3 px-4 py-3">
            {periods && <Dates value={value} change={change} />}
            <label className="block space-y-1">
              <span>{t(periods ? 'map.compare.sharedBase' : 'map.compare.base')}</span>
              <select className={input} value={base} onChange={e => setBase(e.target.value)}>
                {!base && (
                  <option disabled value="">
                    {t('map.compare.choose')}
                  </option>
                )}
                {choices.map(l => (
                  <option key={l.key} disabled={!!l.missingCapability} value={l.key}>
                    {mapLayerPickerText(l, t)}
                  </option>
                ))}
              </select>
            </label>
            {!periods && (
              <p className="border-t border-neutral-200 pt-3 font-semibold dark:border-neutral-700">
                {t('map.compare.sharedData')}
              </p>
            )}
            <fieldset>
              <legend className="mb-1">{t('map.compare.mode')}</legend>
              <div className="flex rounded-lg bg-neutral-100 p-1 dark:bg-neutral-800">
                {(['tracks', 'heatmap', 'off'] as const).map(mode => (
                  <button
                    key={mode}
                    type="button"
                    aria-pressed={value.mode === mode}
                    onClick={() => change({ ...value, mode })}
                    className="min-h-10 flex-1 cursor-pointer rounded-md px-1 text-sm text-neutral-600 aria-pressed:bg-white aria-pressed:text-neutral-950 aria-pressed:shadow-sm dark:text-neutral-300 dark:aria-pressed:bg-neutral-700 dark:aria-pressed:text-white"
                  >
                    {t('map.viewModes.' + mode)}
                  </button>
                ))}
              </div>
            </fieldset>
          </div>
          <button
            type="button"
            aria-expanded={expanded}
            onClick={() => setExpanded(!expanded)}
            className="sticky top-0 z-10 flex min-h-12 w-full cursor-pointer items-center gap-2 border-t border-neutral-200 bg-white px-4 text-sm dark:border-neutral-700 dark:bg-neutral-900"
          >
            <SlidersHorizontal size={16} aria-hidden="true" />
            {t('map.filters.title')}
            <ChevronDown size={16} aria-hidden="true" className={'ml-auto ' + (expanded ? 'rotate-180' : '')} />
          </button>
          {expanded && (
            <div className="space-y-3 px-4 pb-3">
              <ActivityFilters filters={value.filters} onChange={filters => change({ ...value, filters })}>
                {!periods && <Dates value={value} change={change} />}
              </ActivityFilters>
              <button
                className="w-full cursor-pointer py-2 text-base sm:text-sm text-neutral-600 dark:text-neutral-300"
                onClick={() => change(resetSelection(value))}
              >
                {t('map.filters.resetFilters')}
              </button>
            </div>
          )}
        </div>
      </div>
    </div>
  )
}
