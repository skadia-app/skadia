import { Fragment, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import { NO_SUB_TYPE } from '@/api/segments'
import { Spinner } from '@/components/ui/Spinner'
import { useMediaQuery } from '@/hooks/useMediaQuery'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { fmtDuration } from '@/lib/format'
import { fmtTimeGap } from '@/lib/segmentEffortPlaces'
import { type ComparedPerformance, fmtPerformanceDay } from '@/lib/segmentOwnTimes'
import { type SegmentSort, sortOwnTimes } from '@/lib/segmentSort'
import { sportLabel } from '@/lib/sportTaxonomy'
import { RankBadge } from './RankBadge'
import { SegmentSortHeader } from './SegmentSortHeader'
import { SegmentSortSelect } from './SegmentSortSelect'

const PAGE_SIZE = 100

export interface OwnTimesListProps {
  /** The times of the selection, in any order. Undefined until they have arrived. */
  times: ComparedPerformance[] | undefined
  /** Whether there are own times on the segment at all. */
  hasOwnTimes: boolean
  /** False for lifts from map data: they have no ranks, gaps or reasons. */
  hasRanking: boolean
  sort: SegmentSort
  onSort: (sort: SegmentSort) => void
  isLoading: boolean
}

export function OwnTimesList({ times, hasOwnTimes, hasRanking, sort, onSort, isLoading }: OwnTimesListProps) {
  const { t } = useTranslation()
  const wide = useMediaQuery('(min-width: 64rem)', true)
  const [limit, setLimit] = useState(PAGE_SIZE)
  const sorted = useMemo(() => sortOwnTimes(times ?? [], sort), [times, sort])

  if (isLoading) {
    return (
      <p role="status" className="flex items-center gap-2 py-3 text-sm text-neutral-500 dark:text-neutral-400">
        <Spinner />
        {t('segmentDetail.ownTimes.loading')}
      </p>
    )
  }
  if (!times) return null
  if (times.length === 0) {
    return (
      <p className="py-3 text-sm text-neutral-500 dark:text-neutral-400">
        {hasOwnTimes ? t('segmentDetail.ownTimes.emptyInRange') : t('segmentDetail.ownTimes.none')}
      </p>
    )
  }

  // An older server sends no ranks: the times stand without them.
  const showRanks = hasRanking && times.some(time => time.ranked !== undefined)
  const rows = { times: sorted.slice(0, limit), showRanks, showReasons: hasRanking }
  const remaining = Math.min(PAGE_SIZE, sorted.length - limit)
  const count = t('segmentDetail.ownTimes.count', { count: times.length })
  return (
    <div className="space-y-2 text-sm">
      <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2 text-neutral-500 dark:text-neutral-400">
        <p>
          {showRanks
            ? t('segmentDetail.ownTimes.countWithRank', {
                times: count,
                ranked: times.filter(time => time.own_rank != null).length,
              })
            : count}
        </p>
        {!wide && <SegmentSortSelect sort={sort} onSort={onSort} />}
      </div>
      {wide ? <TimesTable {...rows} all={times} sort={sort} onSort={onSort} /> : <TimesCards {...rows} />}
      {remaining > 0 && (
        <button
          type="button"
          onClick={() => setLimit(limit + PAGE_SIZE)}
          className="rounded-lg border border-neutral-300 dark:border-neutral-600 px-3 py-1.5 text-sm font-medium text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT transition-colors cursor-pointer"
        >
          {t('segmentDetail.ownTimes.more', { count: remaining })}
        </button>
      )}
    </div>
  )
}

interface RowsProps {
  times: ComparedPerformance[]
  showRanks: boolean
  showReasons: boolean
}

function useRowTexts() {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  return (time: ComparedPerformance) => ({
    title: time.title || sportLabel(time.sport_type, time.sub_type, { language }),
    subType:
      time.sub_type && time.sub_type !== NO_SUB_TYPE ? sportLabel(time.sport_type, time.sub_type, { language }) : null,
    electric: time.is_electric ? t('segmentsList.leaderboard.electric') : null,
    reason: time.unranked ? t(`segmentDetail.comparison.${time.unranked}`) : null,
    // The best time is the reference itself. A time without a rank has a dash.
    gap:
      time.own_rank == null || time.own_best_time_s == null
        ? '–'
        : time.own_rank === 1
          ? ''
          : fmtTimeGap(time.elapsed_time_s - time.own_best_time_s),
  })
}

function Tag({ children }: { children: string }) {
  return (
    <span className="shrink-0 whitespace-nowrap rounded-full border border-neutral-300 dark:border-neutral-600 px-2 text-xs text-neutral-600 dark:text-neutral-300">
      {children}
    </span>
  )
}

const secondary = 'text-neutral-600 dark:text-neutral-400'

function TimesTable({
  times,
  all,
  showRanks,
  showReasons,
  sort,
  onSort,
}: RowsProps & { all: ComparedPerformance[]; sort: SegmentSort; onSort: (sort: SegmentSort) => void }) {
  const { t } = useTranslation()
  const texts = useRowTexts()
  const showHeartRate = all.some(time => time.avg_heart_rate != null)
  const showPower = all.some(time => time.avg_power_w != null)
  const showGear = all.some(time => time.gear_name)
  const number = `whitespace-nowrap px-3 text-right tabular-nums`
  return (
    <table className="w-full">
      <thead>
        <tr className="whitespace-nowrap border-b border-neutral-200 dark:border-neutral-700 text-left text-neutral-500 dark:text-neutral-400 [&>th]:py-2 [&>th]:font-medium">
          {showRanks && (
            <th scope="col" className="px-3">
              {t('segmentDetail.ownTimes.columns.rank')}
            </th>
          )}
          <SegmentSortHeader
            by="time"
            label={t('segmentDetail.ownTimes.columns.time')}
            sort={sort}
            onSort={onSort}
            className="px-3 text-right"
          />
          {showRanks && (
            <th scope="col" className="px-3 text-right">
              {t('segmentDetail.ownTimes.columns.gap')}
            </th>
          )}
          <SegmentSortHeader
            by="date"
            label={t('segmentDetail.ownTimes.columns.date')}
            sort={sort}
            onSort={onSort}
            className="px-3"
          />
          <th scope="col" className="px-3">
            {t('segmentDetail.ownTimes.columns.activity')}
          </th>
          <th scope="col" className="px-3">
            {t('segmentDetail.ownTimes.columns.subType')}
          </th>
          {showHeartRate && (
            <th scope="col" className="px-3 text-right">
              {t('segmentDetail.ownTimes.columns.heartRate')}
            </th>
          )}
          {showPower && (
            <th scope="col" className="px-3 text-right">
              {t('segmentDetail.ownTimes.columns.power')}
            </th>
          )}
          {showGear && (
            <th scope="col" className="px-3">
              {t('segmentDetail.ownTimes.columns.gear')}
            </th>
          )}
        </tr>
      </thead>
      <tbody>
        {times.map(time => {
          const { title, subType, electric, reason, gap } = texts(time)
          return (
            <tr
              key={time.id}
              className="relative border-b border-neutral-100 dark:border-neutral-800 hover:bg-neutral-50 dark:hover:bg-neutral-800/50 [&>td]:py-2"
            >
              {showRanks && (
                <td className="px-3">
                  <RankBadge rank={time.own_rank} />
                </td>
              )}
              <td className={`${number} font-semibold`}>{fmtDuration(time.elapsed_time_s)}</td>
              {showRanks && <td className={`${number} ${secondary}`}>{gap}</td>}
              <td className={`whitespace-nowrap px-3 tabular-nums ${secondary}`}>{fmtPerformanceDay(time)}</td>
              <td className="w-full max-w-0 px-3">
                <span className="flex items-center gap-2">
                  {/* The link covers the whole row. */}
                  <Link
                    to={`/activities/${time.activity_id}`}
                    title={title}
                    className="truncate after:absolute after:inset-0 focus-visible:outline-none focus-visible:after:ring-2 focus-visible:after:ring-inset focus-visible:after:ring-accent-DEFAULT"
                  >
                    {title}
                  </Link>
                  {showReasons && reason && <Tag>{reason}</Tag>}
                </span>
              </td>
              <td className={`whitespace-nowrap px-3 ${secondary}`}>
                <span className="flex items-center gap-2">
                  {subType ?? (electric ? null : '–')}
                  {electric && <Tag>{electric}</Tag>}
                </span>
              </td>
              {showHeartRate && (
                <td className={`${number} ${secondary}`}>
                  {time.avg_heart_rate == null ? '–' : Math.round(time.avg_heart_rate)}
                </td>
              )}
              {showPower && (
                <td className={`${number} ${secondary}`}>
                  {time.avg_power_w == null ? '–' : Math.round(time.avg_power_w)}
                </td>
              )}
              {showGear && (
                <td className={`max-w-44 truncate px-3 ${secondary}`} title={time.gear_name ?? undefined}>
                  {time.gear_name || '–'}
                </td>
              )}
            </tr>
          )
        })}
      </tbody>
    </table>
  )
}

/** Two lines for each time, for narrow screens. */
function TimesCards({ times, showRanks, showReasons }: RowsProps) {
  const { t } = useTranslation()
  const texts = useRowTexts()
  return (
    <ul>
      {times.map(time => {
        const { title, subType, electric, reason, gap } = texts(time)
        const shown = [
          fmtPerformanceDay(time),
          showReasons && reason,
          subType,
          electric,
          time.avg_heart_rate != null &&
            t('segmentDetail.ownTimes.heartRate', { value: Math.round(time.avg_heart_rate) }),
        ].filter(detail => typeof detail === 'string')
        const details = [...new Set(shown)]
        return (
          <li key={time.id} className="border-b border-neutral-100 dark:border-neutral-800">
            <Link
              to={`/activities/${time.activity_id}`}
              className="flex items-center gap-3 px-1 py-2.5 hover:bg-neutral-50 dark:hover:bg-neutral-800/50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-accent-DEFAULT"
            >
              {showRanks && (
                <span className="w-8 shrink-0 text-center">
                  <RankBadge rank={time.own_rank} />
                </span>
              )}
              <span className="min-w-0 flex-1">
                <span className="block truncate font-medium">{title}</span>
                <span className={`block text-xs wrap-anywhere ${secondary}`}>
                  {/* A line breaks between two details, not inside one. */}
                  {details.map((detail, index) => (
                    <Fragment key={detail}>
                      {index > 0 && ' '}
                      <span className="inline-block">{index < details.length - 1 ? `${detail},` : detail}</span>
                    </Fragment>
                  ))}
                </span>
              </span>
              <span className="shrink-0 self-start text-right tabular-nums">
                <span className="block font-semibold">{fmtDuration(time.elapsed_time_s)}</span>
                {showRanks && <span className={`block text-xs ${secondary}`}>{gap}</span>}
              </span>
            </Link>
          </li>
        )
      })}
    </ul>
  )
}
