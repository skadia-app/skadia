import { useMemo } from 'react'
import type { SegmentStandingProps } from '@/components/SegmentDetail/SegmentStanding'
import { ownBestTime } from '@/lib/segmentOwnTimes'
import { leaderboardQuery, type ResolvedSelection, type SelectionSources, withoutFilters } from '@/lib/segmentSelection'
import { useSegmentLeaderboard } from './useSegmentLeaderboard'
import { type SegmentAnswersState, useOwnTimes } from './useSegmentPerformances'

interface SegmentStandingOptions {
  segmentId: string
  viewerId?: string
  loaded: SegmentAnswersState
  resolved: ResolvedSelection | null
  sources: SelectionSources | null
}

export interface SegmentStandingState {
  /** Undefined without own times in the selection. */
  figures: SegmentStandingProps | undefined
  /** The own times on another course than the usual one could not be loaded. */
  isError: boolean
  isFetching: boolean
  retry: () => void
}

/**
 * The own figures for sport, direction and course. Period and filters do not
 * change them; without any, they come from the same requests as the lists.
 */
export function useSegmentStanding({
  segmentId,
  viewerId,
  loaded,
  resolved,
  sources,
}: SegmentStandingOptions): SegmentStandingState {
  const total = useMemo(() => resolved && withoutFilters(resolved), [resolved])
  const own = useOwnTimes({ segmentId, viewerId, loaded, resolved: total, sources, withGear: false })
  // Times that could not be replaced by those of the course chosen since then say nothing.
  const times = own.isOutdated && own.isError ? undefined : own.times
  const ownTimes = times?.filter(time => time.comparable !== false).length ?? 0

  const query = total ? leaderboardQuery(total) : undefined
  const board = useSegmentLeaderboard({ segmentId, viewerId, query, enabled: !!viewerId && ownTimes > 0 })
  const entry = board.isOutdated ? undefined : board.rows?.find(row => row.user_id === viewerId)
  // Without its offer it is open which leaderboard to ask for.
  const offerFailed = !query && loaded.versionsFailed && !!total?.offer.tabs.includes('leaderboard')

  return {
    figures: times && {
      ownTimes,
      bestTime: ownBestTime(times) ?? undefined,
      place: entry?.rank_overall ?? undefined,
      people: board.people,
      entryTime: entry?.elapsed_time_s,
      gap: entry?.best_time_s === undefined ? undefined : entry.elapsed_time_s - entry.best_time_s,
      isOutdated: own.isOutdated,
      isLoading: board.isLoading || (board.isOutdated && !board.isError) || (offerFailed && loaded.isFetching),
      isError: board.isError || offerFailed,
      onRetry: offerFailed ? loaded.retry : board.retry,
    },
    isError: own.isError,
    isFetching: own.isFetching,
    retry: own.retry,
  }
}
