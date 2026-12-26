import { useNavigate } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { AlertCircle, Wrench } from 'lucide-react'
import { sportLabel } from '@/lib/sportTaxonomy'
import { fmtDuration, fmtDateCompact } from '@/lib/format'
import type { ComparedPerformance } from '@/hooks/useSegmentPerformances'
import { isSupportedLanguage, FALLBACK_LANGUAGE } from '@/i18n/languages'
import { supportedLanguageFrom } from '@/i18n/localizedString'

/** An activity can pass a segment several times, for example with every lap of a lap course. */
const countActivities = (performances: ComparedPerformance[]) => new Set(performances.map(p => p.activity_id)).size

interface SegmentActivityListProps {
  performances: ComparedPerformance[]
  totalActivitiesInSelection: number
  hasAnyPerformances: boolean
  isLoading: boolean
  isFetching: boolean
  /** The last load failed. Rides loaded before stay visible. */
  isError: boolean
  onRetry: () => void
}

export function SegmentActivityList({
  performances,
  totalActivitiesInSelection,
  hasAnyPerformances,
  isLoading,
  isFetching,
  isError,
  onRetry,
}: SegmentActivityListProps) {
  const navigate = useNavigate()
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(isSupportedLanguage(i18n.language) ? i18n.language : FALLBACK_LANGUAGE)

  const shown = countActivities(performances)
  const total = totalActivitiesInSelection

  return (
    <div className="flex flex-col gap-3">
      {/* Activity list */}
      <div className="flex flex-col gap-2 max-h-72 overflow-y-auto">
        {isLoading && (
          <div className="text-sm text-neutral-500 dark:text-neutral-400">
            {t('segmentDetail.activityList.loading')}
          </div>
        )}
        {!isLoading && isError && (
          <div
            role="alert"
            className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-red-200 dark:border-red-800 bg-red-50 dark:bg-red-950/30 px-3 py-2 text-sm text-red-800 dark:text-red-200"
          >
            <span className="flex items-center gap-2">
              <AlertCircle className="h-4 w-4 shrink-0" />
              {t('segmentDetail.activityList.loadError')}
            </span>
            <button
              type="button"
              onClick={onRetry}
              disabled={isFetching}
              className="rounded-lg border border-red-300 dark:border-red-700 px-2.5 py-1 text-xs font-medium text-red-800 dark:text-red-200 hover:bg-red-100 dark:hover:bg-red-900/40 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT transition-colors cursor-pointer disabled:cursor-wait disabled:opacity-60"
            >
              {t('common.retry')}
            </button>
          </div>
        )}
        {!isLoading && !isError && !hasAnyPerformances && (
          <div className="text-sm text-neutral-500 dark:text-neutral-400">
            {t('segmentDetail.activityList.noOwnRides')}
          </div>
        )}
        {!isLoading && !isError && hasAnyPerformances && performances.length === 0 && (
          <div className="text-sm text-neutral-500 dark:text-neutral-400">
            {t('segmentDetail.activityList.emptyInRange')}
          </div>
        )}
        {!isLoading &&
          performances.map(perf => (
            <button
              key={perf.id}
              type="button"
              onClick={() => navigate(`/activities/${perf.activity_id}`)}
              className="min-w-0 shrink-0 text-left p-3 border border-neutral-200 dark:border-neutral-700 rounded-lg hover:border-neutral-300 dark:hover:border-neutral-600 hover:bg-neutral-50 dark:hover:bg-neutral-800/50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT transition-colors cursor-pointer"
            >
              <div className="font-medium text-sm truncate text-neutral-900 dark:text-neutral-100">
                {perf.title || sportLabel(perf.sport_type, perf.sub_type, { language })}
              </div>
              <div className="text-xs text-neutral-500 dark:text-neutral-400 flex flex-wrap gap-2 mt-1">
                <span>{fmtDateCompact(perf.started_at, perf.timezone)}</span>
                <span>·</span>
                <span>{fmtDuration(perf.elapsed_time_s)}</span>
                <span>·</span>
                <span>{sportLabel(perf.sport_type, perf.sub_type, { language })}</span>
                {!perf.comparable && (
                  <>
                    <span>·</span>
                    <span className="font-medium text-neutral-700 dark:text-neutral-300">
                      {t('segmentDetail.comparison.otherVersion')}
                    </span>
                  </>
                )}
                {perf.gear_name && (
                  <>
                    <span>·</span>
                    <span className="inline-flex min-w-0 items-center gap-1 wrap-anywhere text-neutral-600 dark:text-neutral-400">
                      <Wrench className="w-3 h-3" />
                      {perf.gear_name}
                    </span>
                  </>
                )}
              </div>
            </button>
          ))}
      </div>

      {/* Result count */}
      {!isLoading && performances.length > 0 && (
        <div className="text-xs text-neutral-500 dark:text-neutral-400">
          {shown === total
            ? t('segmentDetail.activityList.count', { count: total })
            : t('segmentDetail.activityList.filteredCount', { count: shown, filtered: shown, total })}
        </div>
      )}
    </div>
  )
}
