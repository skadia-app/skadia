import { useEffect } from 'react'
import type { Segment } from '@/api/segments'
import { leaderboardQuery } from '@/lib/segmentSelection'
import { useSegmentLeaderboard } from './useSegmentLeaderboard'
import { useOwnTimes, useSegmentAnswers } from './useSegmentPerformances'
import { useSegmentSelection } from './useSegmentSelection'

/** The selection of the segment page and everything it applies to. */
export function useSegmentResults(segment: Segment | undefined, viewerId?: string) {
  const segmentId = segment?.id ?? ''
  const loaded = useSegmentAnswers(segmentId, viewerId)
  const selection = useSegmentSelection({ segment, signedIn: !!viewerId, answers: loaded.answers })
  const { resolved, sources, dropFilters } = selection
  const own = useOwnTimes({ segmentId, viewerId, loaded, resolved, sources, withGear: true })
  const trend = useOwnTimes({ segmentId, viewerId, loaded, resolved, sources, withGear: !resolved?.gearRests })
  const leaderboard = useSegmentLeaderboard({
    segmentId,
    viewerId,
    query: resolved ? leaderboardQuery(resolved) : undefined,
    sort: resolved?.selection.sort,
    enabled: resolved?.selection.tab === 'leaderboard',
  })

  // Offer and lists are separate answers and can come from different servers.
  const ignored = own.ignoresFilters || trend.ignoresFilters || leaderboard.ignoresFilters
  useEffect(() => {
    if (ignored) dropFilters()
  }, [ignored, dropFilters])

  return { loaded, selection, own, trend, leaderboard }
}

export type SegmentResultsState = ReturnType<typeof useSegmentResults>
