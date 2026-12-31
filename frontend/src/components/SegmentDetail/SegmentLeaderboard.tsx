import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { Spinner } from '@/components/ui/Spinner'
import type { SegmentLeaderboardState } from '@/hooks/useSegmentLeaderboard'
import type { SegmentAnswersState } from '@/hooks/useSegmentPerformances'
import { LeaderboardTable } from './LeaderboardTable'
import { SegmentLoadError } from './SegmentLoadError'

interface SegmentLeaderboardProps {
  leaderboard: SegmentLeaderboardState
  viewerId?: string
  /** Where the offer comes from. Without it an empty list means nothing. */
  loaded: SegmentAnswersState
  /** Shown if the list has no rows. */
  empty: ReactNode
}

/** The best time of every person in the selection of the page. */
export function SegmentLeaderboard({ leaderboard, viewerId, loaded, empty }: SegmentLeaderboardProps) {
  const { t } = useTranslation()
  const { rows, people, isOutdated, isLoading, isError } = leaderboard
  const failed = isError || loaded.versionsFailed
  return (
    <div className="space-y-3 text-sm [overflow-wrap:anywhere]">
      {failed && (
        <SegmentLoadError
          message={t('segmentsList.leaderboard.failed')}
          onRetry={() => {
            loaded.retry()
            if (isError) leaderboard.retry()
          }}
          busy={leaderboard.isFetching || loaded.isFetching}
        />
      )}
      {(isLoading || isOutdated) && (
        <p role="status" className="flex items-center gap-2 text-neutral-600 dark:text-neutral-300">
          <Spinner />
          {t('segmentsList.leaderboard.loading')}
        </p>
      )}
      {rows?.length ? (
        <div className={isOutdated ? 'space-y-3 opacity-50 transition-opacity' : 'space-y-3'} aria-busy={isOutdated}>
          {people !== undefined && (
            <p className="text-neutral-600 dark:text-neutral-300">
              {t('segmentsList.leaderboard.people', { count: people })}
            </p>
          )}
          <LeaderboardTable entries={rows} viewerId={viewerId} />
        </div>
      ) : (
        !failed && !isLoading && !isOutdated && empty
      )}
    </div>
  )
}
