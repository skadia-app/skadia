import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { Spinner } from '@/components/ui/Spinner'
import { useMediaQuery } from '@/hooks/useMediaQuery'
import { MAX_ROWS, type SegmentLeaderboardState } from '@/hooks/useSegmentLeaderboard'
import type { SegmentAnswersState } from '@/hooks/useSegmentPerformances'
import type { SegmentSort } from '@/lib/segmentSort'
import { cn } from '@/lib/utils'
import { LeaderboardTable } from './LeaderboardTable'
import { MoreRowsButton } from './MoreRowsButton'
import { SegmentLoadError } from './SegmentLoadError'
import { SegmentSortSelect } from './SegmentSortSelect'

interface SegmentLeaderboardProps {
  leaderboard: SegmentLeaderboardState
  viewerId?: string
  /** Where the offer comes from. Without it an empty list means nothing. */
  loaded: SegmentAnswersState
  onSort: (sort: SegmentSort) => void
  /** Shown if the list has no rows. */
  empty: ReactNode
}

/** The best time of every person in the selection of the page. */
export function SegmentLeaderboard({ leaderboard, viewerId, loaded, onSort, empty }: SegmentLeaderboardProps) {
  const { t } = useTranslation()
  const wide = useMediaQuery('(min-width: 64rem)', true)
  const { rows, listed, sort, sortable, people, remaining, isOutdated, isLoading, isFetching, isError } = leaderboard
  const failed = isError || loaded.versionsFailed
  const error = failed && (
    <SegmentLoadError
      message={t('segmentsList.leaderboard.failed')}
      onRetry={() => {
        loaded.retry()
        if (isError) leaderboard.retry()
      }}
      busy={isFetching || loaded.isFetching}
    />
  )
  const loading = (isLoading || isOutdated) && !error && (
    <p role="status" className="flex items-center gap-2 text-neutral-600 dark:text-neutral-300">
      <Spinner />
      {t('segmentsList.leaderboard.loading')}
    </p>
  )
  if (!rows?.length) {
    return <div className="space-y-3 text-sm">{error || loading || empty}</div>
  }
  return (
    <div className="space-y-3 text-sm [overflow-wrap:anywhere]">
      {loading}
      <div className={cn('space-y-2', isOutdated && 'opacity-50 transition-opacity')} aria-busy={isOutdated}>
        <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2 text-neutral-500 dark:text-neutral-400">
          {people !== undefined && <p>{t('segmentsList.leaderboard.people', { count: people })}</p>}
          {sortable && !wide && <SegmentSortSelect sort={sort} onSort={onSort} />}
        </div>
        <LeaderboardTable
          entries={rows}
          viewerId={viewerId}
          listed={listed}
          sort={sort}
          onSort={sortable ? onSort : undefined}
          wide={wide}
        />
      </div>
      {error ||
        (remaining > 0 && <MoreRowsButton count={remaining} onClick={leaderboard.showMore} busy={isFetching} />)}
      {sortable && listed >= MAX_ROWS && people !== undefined && people > rows.length && (
        <p className="text-neutral-600 dark:text-neutral-300">
          {t('segmentsList.leaderboard.limit', { limit: MAX_ROWS })}
        </p>
      )}
    </div>
  )
}
