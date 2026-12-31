import { useQuery } from '@tanstack/react-query'
import { fetchSegmentLeaderboard, type LeaderboardEntry, type SegmentLeaderboardQuery } from '@/api/segments'

export interface SegmentLeaderboardOptions {
  segmentId: string
  viewerId?: string
  /** Undefined if there is nothing to ask for. */
  query: SegmentLeaderboardQuery | undefined
  enabled: boolean
}

export interface SegmentLeaderboardState {
  /** Undefined until they have arrived. */
  rows: LeaderboardEntry[] | undefined
  /** The number of people on the whole list. */
  people: number | undefined
  /** The rows still belong to the selection before. */
  isOutdated: boolean
  isLoading: boolean
  isFetching: boolean
  isError: boolean
  /** The server answered without applying the filters. */
  ignoresFilters: boolean
  retry: () => void
}

/** The best time of every person for one selection. */
export function useSegmentLeaderboard({
  segmentId,
  viewerId,
  query,
  enabled,
}: SegmentLeaderboardOptions): SegmentLeaderboardState {
  const entries = useQuery({
    queryKey: ['segment-leaderboard', segmentId, viewerId, query],
    queryFn: ({ signal }) => fetchSegmentLeaderboard(segmentId, query, signal),
    enabled: enabled && !!query,
    placeholderData: (previous, last) =>
      last?.queryKey[1] === segmentId && last?.queryKey[2] === viewerId ? previous : undefined,
  })
  const data = query && entries.data
  // A list without the number of people comes from a server that knows neither period nor filters.
  const unfiltered = !entries.isPlaceholderData && !!data?.length && data[0].participant_count === undefined
  const ignoresPeriod = unfiltered && !!(query?.from || query?.to)
  const ignoresFilters = unfiltered && !!(query?.sub_type || query?.electric_mode)
  const rows = ignoresPeriod || ignoresFilters ? undefined : data
  return {
    rows,
    people: entries.isPlaceholderData || !rows ? undefined : rows.length ? rows[0].participant_count : 0,
    isOutdated: !!query && entries.isPlaceholderData,
    isLoading: entries.isLoading,
    isFetching: entries.isFetching,
    isError: entries.isError || ignoresPeriod,
    ignoresFilters,
    retry: () => void entries.refetch(),
  }
}
