import { useQuery } from '@tanstack/react-query'
import { useRef, useState } from 'react'
import { fetchSegmentLeaderboard, type LeaderboardEntry, type SegmentLeaderboardQuery } from '@/api/segments'
import { FASTEST_FIRST, isSameSort, type SegmentSort } from '@/lib/segmentSort'

/** The first rows, and how many more a click adds. The server lists as many without being told. */
const PAGE_SIZE = 100
/** The server lists no more than this. */
export const MAX_ROWS = 1000

export interface SegmentLeaderboardOptions {
  segmentId: string
  viewerId?: string
  /** The selection without order and length. Undefined if there is nothing to ask for. */
  query: SegmentLeaderboardQuery | undefined
  sort?: SegmentSort
  enabled?: boolean
}

export interface SegmentLeaderboardState {
  /** Undefined until they have arrived. The entry of the viewer follows at the end if it is further back. */
  rows: LeaderboardEntry[] | undefined
  /** How many of the rows belong to the list itself. */
  listed: number
  /** The order of the rows. */
  sort: SegmentSort
  /** False for an older server: it knows neither order nor length. */
  sortable: boolean
  /** The number of people on the whole list. */
  people: number | undefined
  /** How many rows the next click adds. */
  remaining: number
  showMore: () => void
  /** The rows still belong to the selection or order before. */
  isOutdated: boolean
  isLoading: boolean
  isFetching: boolean
  isError: boolean
  /** The server answered without applying the filters. */
  ignoresFilters: boolean
  retry: () => void
}

interface ShownRows {
  viewer: string
  selection: string
  sort: SegmentSort
  limit: number
  rows: LeaderboardEntry[]
}

/** What an answer leaves out. Without the number of people it comes from a server that knows neither period nor filters. */
function ignoredBy(query: SegmentLeaderboardQuery | undefined, rows: LeaderboardEntry[] | undefined) {
  const unfiltered = !!rows?.length && rows[0].participant_count === undefined
  return {
    period: unfiltered && !!(query?.from || query?.to),
    filters: unfiltered && !!(query?.sub_type || query?.electric_mode),
  }
}

function lengthOf({ rows, limit }: ShownRows) {
  const people = rows.length ? rows[0].participant_count : 0
  const sortable = rows[0]?.best_time_s !== undefined
  // Where only the viewer is missing, the entry at the end is in its place.
  const isWhole = rows.length > 0 && rows.length >= (people ?? Infinity)
  const listed = isWhole ? rows.length : sortable ? limit : PAGE_SIZE
  const rest = sortable && listed < MAX_ROWS ? (people ?? 0) - rows.length : 0
  return { people, sortable, listed, remaining: Math.min(PAGE_SIZE, Math.max(0, rest)) }
}

const NOTHING_SHOWN = { people: undefined, sortable: false, listed: PAGE_SIZE, remaining: 0 }

/**
 * The best time of every person for one selection. A longer list is asked for as
 * a whole, so that all rows, places and gaps are of the same moment. The rows
 * before stay until it is here.
 */
export function useSegmentLeaderboard({
  segmentId,
  viewerId,
  query,
  sort = FASTEST_FIRST,
  enabled = true,
}: SegmentLeaderboardOptions): SegmentLeaderboardState {
  const viewer = `${segmentId}/${viewerId ?? ''}`
  const selection = `${viewer}/${JSON.stringify(query)}`
  const [length, setLength] = useState({ selection, limit: PAGE_SIZE })
  const limit = length.selection === selection ? length.limit : PAGE_SIZE
  const request = query && {
    ...query,
    ...(!isSameSort(sort, FASTEST_FIRST) && { sort: sort.by, order: sort.order }),
    ...(limit > PAGE_SIZE && { limit }),
  }
  const entries = useQuery({
    queryKey: ['segment-leaderboard', segmentId, viewerId, request],
    queryFn: ({ signal }) => fetchSegmentLeaderboard(segmentId, request, signal),
    enabled: enabled && !!query,
  })

  const data = query && entries.data
  const ignored = ignoredBy(query, data)
  const isError = entries.isError || ignored.period

  const last = useRef<ShownRows>(undefined)
  if (data && !ignored.period && !ignored.filters && last.current?.rows !== data) {
    last.current = { viewer, selection, sort, limit, rows: data }
  }
  let shown = query && last.current
  // After a failure only rows of the same selection may stay.
  if (shown?.viewer !== viewer || (isError && shown.selection !== selection)) shown = undefined

  const isCurrent = shown?.selection === selection
  const wanted = shown && isError ? shown.sort : sort
  const { people, remaining, listed, sortable } = shown ? lengthOf(shown) : NOTHING_SHOWN
  return {
    rows: shown?.rows,
    listed,
    sort: wanted,
    sortable,
    people: isCurrent ? people : undefined,
    remaining: isCurrent ? remaining : 0,
    showMore: () => setLength({ selection, limit: Math.min(listed + PAGE_SIZE, MAX_ROWS) }),
    isOutdated: !!shown && (!isCurrent || !isSameSort(shown.sort, wanted)),
    isLoading: entries.isLoading && !shown,
    isFetching: entries.isFetching,
    isError,
    ignoresFilters: ignored.filters,
    retry: () => void entries.refetch(),
  }
}
