import { useTranslation } from 'react-i18next'
import type { Activity } from '@/api/types'
import type { useUnlocatedActivities } from '@/hooks/useUnlocatedActivities'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { displayActivityTitle } from '@/lib/activityTitle'
import { fmtDate } from '@/lib/format'
import { sportLabel } from '@/lib/sportTaxonomy'

interface Props {
  list: ReturnType<typeof useUnlocatedActivities>
  /** Makes the rows draggable. */
  onDragStart?: (e: React.DragEvent, activityId: string) => void
  onDragEnd?: () => void
  disabled?: boolean
}

/** Filters and selectable rows. Fills the height its flex column leaves and scrolls there. */
export function UnlocatedActivityList({ list, onDragStart, onDragEnd, disabled }: Props) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const { isLoaded, isError, isFetching, retry, rows, sportTypes, search, setSearch, sportFilter, setSportFilter } =
    list
  const { selectedIds, toggleActivity, toggleAll, allSelected, someSelected } = list

  return (
    <>
      {/* Search + Sport filter */}
      <div className="px-3 py-2 space-y-2 border-b border-neutral-100 dark:border-neutral-800">
        <input
          type="text"
          disabled={disabled}
          value={search}
          onChange={e => setSearch(e.target.value)}
          placeholder={t('indoorAssign.searchPlaceholder')}
          className="w-full px-2.5 py-1.5 text-xs rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100 outline-none focus:border-accent-400"
        />
        <select
          aria-label={t('sportFilter.sportType')}
          disabled={disabled}
          value={sportFilter}
          onChange={e => setSportFilter(e.target.value)}
          className="w-full px-2.5 py-1.5 text-xs rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100 outline-none focus:border-accent-400"
        >
          <option value="">{t('indoorAssign.allSports')}</option>
          {sportTypes.map(s => (
            <option key={s} value={s}>
              {sportLabel(s, undefined, { language })}
            </option>
          ))}
        </select>
      </div>

      {/* Also above an older list that could not be read again. */}
      {isError && (
        <div role="alert" className="flex-shrink-0 px-3 py-2 text-center text-xs text-red-600 dark:text-red-400">
          {t('tagsPage.activities.loadError')}{' '}
          <button
            type="button"
            onClick={retry}
            disabled={isFetching}
            className="text-accent-DEFAULT hover:underline cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
          >
            {t('common.retry')}
          </button>
        </div>
      )}

      {/* Activity list. In a low window the whole panel scrolls too. */}
      <div className="min-h-32 flex-1 overflow-y-auto">
        {!isLoaded ? (
          !isError && <div className="py-8 text-center text-xs text-neutral-400">{t('common.loading')}</div>
        ) : rows.length === 0 ? (
          <div className="py-8 text-center text-xs text-neutral-400">{t('indoorAssign.empty')}</div>
        ) : (
          <>
            <div className="px-3 py-1.5 border-b border-neutral-100 dark:border-neutral-800">
              <label className="flex items-center gap-2 cursor-pointer text-xs text-neutral-500 dark:text-neutral-400">
                <input
                  type="checkbox"
                  disabled={disabled}
                  checked={allSelected}
                  ref={el => {
                    if (el) el.indeterminate = someSelected
                  }}
                  onChange={toggleAll}
                  className="w-3 h-3 rounded"
                />
                {t('indoorAssign.selectAll', { count: rows.length })}
              </label>
            </div>
            {rows.map(act => (
              <ActivityRow
                key={act.id}
                activity={act}
                selected={selectedIds.has(act.id)}
                disabled={disabled}
                onToggle={() => toggleActivity(act.id)}
                onDragStart={onDragStart && (e => onDragStart(e, act.id))}
                onDragEnd={onDragEnd}
              />
            ))}
          </>
        )}
      </div>
    </>
  )
}

interface RowProps {
  activity: Activity
  selected: boolean
  disabled?: boolean
  onToggle: () => void
  onDragStart?: (e: React.DragEvent) => void
  onDragEnd?: () => void
}

function ActivityRow({ activity, selected, disabled, onToggle, onDragStart, onDragEnd }: RowProps) {
  const { i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const sport = sportLabel(activity.sport_type, undefined, { language })
  const dateStr = activity.started_at
    ? fmtDate(
        activity.started_at,
        { weekday: 'short', day: '2-digit', month: '2-digit' },
        activity.timezone,
        i18n.language,
      )
    : ''
  const dur = activity.elapsed_time_s
    ? `${Math.floor(activity.elapsed_time_s / 3600)}h ${Math.floor((activity.elapsed_time_s % 3600) / 60)}m`
    : ''
  const cursor = onDragStart ? 'cursor-grab active:cursor-grabbing' : 'cursor-pointer'
  return (
    <label
      draggable={onDragStart !== undefined}
      onDragStart={onDragStart}
      onDragEnd={onDragEnd}
      className={`flex items-start gap-2 px-3 py-2 select-none ${cursor} hover:bg-neutral-50 dark:hover:bg-neutral-800/30 border-b border-neutral-50 dark:border-neutral-800/50 last:border-0`}
    >
      <input
        type="checkbox"
        disabled={disabled}
        checked={selected}
        onChange={onToggle}
        className="w-3.5 h-3.5 rounded mt-0.5 flex-shrink-0"
      />
      <div className="min-w-0 flex-1">
        <div className="text-xs font-medium text-neutral-800 dark:text-neutral-200 truncate">
          {displayActivityTitle(activity, sport)}
        </div>
        <div className="text-xs text-neutral-400 flex items-center gap-1.5 mt-0.5 flex-wrap">
          <span>{sport}</span>
          {dateStr && <span>{dateStr}</span>}
          {dur && <span>{dur}</span>}
        </div>
      </div>
    </label>
  )
}
