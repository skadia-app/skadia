import { useRef, useState, type Dispatch, type SetStateAction } from 'react'
import { useTranslation } from 'react-i18next'
import { addWeeks, subWeeks } from 'date-fns'
import { ChevronDown, ChevronLeft, ChevronRight } from 'lucide-react'
import { useClickOutside } from '@/hooks/useClickOutside'
import DateRangePopover from '@/components/DateRangePopover'
import Toggle from '@/components/Toggle'
import type { useCalendarMaintenance } from './useCalendarMaintenance'
import { CALENDAR_WEEK_COUNT, type ViewTab, type YearViewMode } from './useCalendarData'

interface CalendarControlsProps {
  tab: ViewTab
  setTab: (tab: ViewTab) => void
  yearViewMode: YearViewMode
  setYearViewMode: (mode: YearViewMode) => void
  selectedYear: number
  setSelectedYear: Dispatch<SetStateAction<number>>
  anchorDate: Date
  setAnchorDate: Dispatch<SetStateAction<Date>>
  showHealthData: boolean
  toggleHealthData: () => void
  maintenance: ReturnType<typeof useCalendarMaintenance>
}

export default function CalendarControls({
  tab,
  setTab,
  yearViewMode,
  setYearViewMode,
  selectedYear,
  setSelectedYear,
  anchorDate,
  setAnchorDate,
  showHealthData,
  toggleHealthData,
  maintenance,
}: CalendarControlsProps) {
  const { t } = useTranslation()
  const weekCount = CALENDAR_WEEK_COUNT
  const currentYear = new Date().getFullYear()
  // Year picker dropdown
  const [yearPickerOpen, setYearPickerOpen] = useState(false)
  const yearPickerRef = useRef<HTMLDivElement>(null)

  useClickOutside(yearPickerRef, () => setYearPickerOpen(false), yearPickerOpen)

  // ── Navigation ────────────────────────────────────────────────────────────
  function goBack() {
    setAnchorDate(prev => subWeeks(prev, weekCount))
  }

  function goForward() {
    setAnchorDate(prev => addWeeks(prev, weekCount))
  }

  function goPrevYear() {
    setSelectedYear(y => y - 1)
  }

  function goNextYear() {
    setSelectedYear(y => y + 1)
  }

  return (
    <div className="flex items-center justify-between mb-4 flex-wrap gap-3">
      <h1 className="text-2xl font-semibold text-neutral-900 dark:text-neutral-100">{t('calendar.title')}</h1>

      <div className="flex items-center gap-3 flex-wrap">
        {/* Health data toggle — only in weeks view — FIRST position */}
        <label
          className={`flex items-center gap-1.5 cursor-pointer select-none text-xs text-neutral-600 dark:text-neutral-300 ${tab !== 'weeks' ? 'hidden' : ''}`}
        >
          <div
            onClick={toggleHealthData}
            className={[
              'relative w-8 h-4 rounded-full transition-colors cursor-pointer',
              showHealthData ? 'bg-[color:var(--color-accent-DEFAULT)]' : 'bg-neutral-300 dark:bg-neutral-600',
            ].join(' ')}
          >
            <div
              className={[
                'absolute top-0.5 w-3 h-3 rounded-full bg-white shadow transition-transform',
                showHealthData ? 'translate-x-4' : 'translate-x-0.5',
              ].join(' ')}
            />
          </div>
          {t('calendar.healthData')}
        </label>

        {/* Workshop maintenance toggle — only for accounts with an active workshop */}
        {maintenance.active && (
          <label className="flex items-center gap-1.5 cursor-pointer select-none text-xs text-neutral-600 dark:text-neutral-300">
            <Toggle
              size="sm"
              checked={maintenance.shown}
              onChange={maintenance.toggle}
              aria-label={t('calendar.maintenance.toggle')}
            />
            <span aria-hidden="true">{t('calendar.maintenance.toggle')}</span>
          </label>
        )}

        {/* Tab Toggle */}
        <div className="flex rounded-lg overflow-hidden border border-neutral-200 dark:border-neutral-700 text-xs">
          <button
            onClick={() => setTab('weeks')}
            className={
              tab === 'weeks'
                ? 'px-3 py-1.5 bg-neutral-900 dark:bg-neutral-100 text-white dark:text-neutral-900 font-medium cursor-pointer'
                : 'px-3 py-1.5 hover:bg-neutral-100 dark:hover:bg-neutral-800 text-neutral-600 dark:text-neutral-300 cursor-pointer transition-colors'
            }
          >
            {t('calendar.tabs.weeks')}
          </button>
          <button
            onClick={() => setTab('year')}
            className={
              tab === 'year'
                ? 'px-3 py-1.5 bg-neutral-900 dark:bg-neutral-100 text-white dark:text-neutral-900 font-medium cursor-pointer'
                : 'px-3 py-1.5 hover:bg-neutral-100 dark:hover:bg-neutral-800 text-neutral-600 dark:text-neutral-300 cursor-pointer transition-colors'
            }
          >
            {t('calendar.tabs.year')}
          </button>
        </div>

        {/* View mode toggle — calendar/TSS heatmap */}
        <div className="flex rounded-lg overflow-hidden border border-neutral-200 dark:border-neutral-700 text-xs">
          <button
            onClick={() => setYearViewMode('calendar')}
            className={
              yearViewMode === 'calendar'
                ? 'px-3 py-1.5 bg-neutral-900 dark:bg-neutral-100 text-white dark:text-neutral-900 font-medium cursor-pointer'
                : 'px-3 py-1.5 hover:bg-neutral-100 dark:hover:bg-neutral-800 text-neutral-600 dark:text-neutral-300 cursor-pointer transition-colors'
            }
          >
            {t('calendar.viewModes.calendar')}
          </button>
          <button
            onClick={() => setYearViewMode('heatmap')}
            className={
              yearViewMode === 'heatmap'
                ? 'px-3 py-1.5 bg-neutral-900 dark:bg-neutral-100 text-white dark:text-neutral-900 font-medium cursor-pointer'
                : 'px-3 py-1.5 hover:bg-neutral-100 dark:hover:bg-neutral-800 text-neutral-600 dark:text-neutral-300 cursor-pointer transition-colors'
            }
          >
            {t('calendar.viewModes.heatmap')}
          </button>
        </div>

        {/* Week navigation — left side: arrows, right side: date popover */}
        <div className={`flex items-center gap-2 ml-auto ${tab !== 'weeks' ? 'hidden' : ''}`}>
          <div className="flex items-center gap-1">
            <button
              type="button"
              onClick={goBack}
              aria-label={t('calendar.navigation.previousWeeks', { count: weekCount })}
              title={t('calendar.navigation.previousWeeks', { count: weekCount })}
              className="px-2.5 py-1.5 text-xs rounded-md border border-neutral-200 dark:border-neutral-700
                           text-neutral-600 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800 cursor-pointer transition-colors"
            >
              <span aria-hidden="true">‹</span>
            </button>
            <button
              type="button"
              onClick={goForward}
              aria-label={t('calendar.navigation.nextWeeks', { count: weekCount })}
              title={t('calendar.navigation.nextWeeks', { count: weekCount })}
              className="px-2.5 py-1.5 text-xs rounded-md border border-neutral-200 dark:border-neutral-700
                           text-neutral-600 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800 cursor-pointer transition-colors"
            >
              <span aria-hidden="true">›</span>
            </button>
          </div>
          <DateRangePopover anchorDate={anchorDate} onSelect={setAnchorDate} tab={tab} />
        </div>

        {/* Year navigation with dropdown picker — hidden when weeks view */}
        <div className={`flex items-center gap-2 ${tab !== 'year' ? 'hidden' : ''}`} ref={yearPickerRef}>
          <button
            onClick={goPrevYear}
            className="p-1.5 rounded-md border border-neutral-200 dark:border-neutral-700
                             text-neutral-600 dark:text-neutral-400 hover:bg-neutral-50 dark:hover:bg-neutral-700
                             hover:text-neutral-700 dark:hover:text-neutral-300 cursor-pointer transition-colors"
            title={t('calendar.navigation.previousYear')}
          >
            <ChevronLeft className="w-4 h-4" />
          </button>

          {/* Clickable year label */}
          <div className="relative">
            <button
              onClick={() => setYearPickerOpen(prev => !prev)}
              className="px-3.5 py-1.5 text-sm font-bold rounded-md border border-neutral-200 dark:border-neutral-700
                               text-neutral-800 dark:text-neutral-100 hover:bg-neutral-50 dark:hover:bg-neutral-700
                               cursor-pointer transition-colors min-w-[4rem] text-center flex items-center gap-1.5 justify-center
                               hover:text-accent-DEFAULT dark:hover:text-accent-DEFAULT"
            >
              {selectedYear}
              <ChevronDown className={`w-4 h-4 transition-transform ${yearPickerOpen ? 'rotate-180' : ''}`} />
            </button>

            {yearPickerOpen && (
              <div
                className="absolute top-full left-1/2 -translate-x-1/2 mt-2 z-50
                                    rounded-lg border border-neutral-200 dark:border-neutral-700
                                    bg-white dark:bg-neutral-800 shadow-lg
                                    max-h-56 overflow-y-auto py-1.5 min-w-[5.5rem]"
              >
                {Array.from({ length: currentYear - 2010 + 2 }, (_, i) => currentYear + 1 - i).map(year => (
                  <button
                    key={year}
                    onClick={() => {
                      setSelectedYear(year)
                      setYearPickerOpen(false)
                    }}
                    className={[
                      'w-full px-4 py-2 text-sm text-left cursor-pointer transition-colors',
                      year === selectedYear
                        ? 'bg-[color:var(--color-accent-DEFAULT)] text-white font-semibold'
                        : 'text-neutral-700 dark:text-neutral-300 hover:bg-[color:var(--color-accent-100)] dark:hover:bg-neutral-700 hover:text-neutral-900 dark:hover:text-neutral-100',
                    ].join(' ')}
                  >
                    {year}
                  </button>
                ))}
              </div>
            )}
          </div>

          <button
            onClick={goNextYear}
            disabled={selectedYear >= currentYear + 1}
            className="p-1.5 rounded-md border border-neutral-200 dark:border-neutral-700
                             text-neutral-600 dark:text-neutral-400 hover:bg-neutral-50 dark:hover:bg-neutral-700
                             hover:text-neutral-700 dark:hover:text-neutral-300 cursor-pointer transition-colors
                             disabled:opacity-40 disabled:cursor-not-allowed disabled:hover:bg-transparent disabled:hover:text-neutral-400"
            title={t('calendar.navigation.nextYear')}
          >
            <ChevronRight className="w-4 h-4" />
          </button>
        </div>
      </div>
    </div>
  )
}
