import { useQuery } from '@tanstack/react-query'
import { useMemo, useRef } from 'react'
import {
  fetchSegmentPerformances,
  fetchSegmentVersions,
  isImportedLift,
  type SegmentPerformance,
  type SegmentPerformancesResponse,
  type SegmentVersions,
} from '@/api/segments'
import {
  type DayRange,
  isSelected,
  performancesQuery,
  type ResolvedSelection,
  type SelectionSources,
} from '@/lib/segmentSelection'
import { type ComparedPerformance, comparePerformance, performanceDay, withoutRanks } from '@/lib/segmentOwnTimes'

/** For an older server, which ignores the period. The dates are days of the activity, as the list shows them. */
function filterByDateRange(times: SegmentPerformance[], { from, to }: DayRange): SegmentPerformance[] {
  if (!from && !to) return times
  return times.filter(time => {
    const day = performanceDay(time)
    return (!from || day >= from) && (!to || day <= to)
  })
}

/** Starts of the versions whose times do not compare with those of the version before. */
function versionChangesOf(versions: SegmentVersions['versions']): number[] {
  return versions.flatMap(({ valid_from_at: start, leaderboard_group_id: group }, i) => {
    if (i === 0 || !start || (group && group === versions[i - 1].leaderboard_group_id)) return []
    return [Date.parse(start)]
  })
}

function versionStartsOf(versions: SegmentVersions['versions']): number[] {
  return versions.flatMap(({ valid_from_at: start }) => (start ? [Date.parse(start)] : []))
}

const NO_CHANGES: number[] = []

// The comparison and the version list share one request per viewer.
export function segmentPeriodsQuery(segmentId: string, viewerId?: string) {
  return {
    queryKey: ['segment-versions', segmentId, viewerId, 'periods'],
    queryFn: () => fetchSegmentVersions(segmentId),
  }
}

interface SegmentAnswers {
  /** All own times, without period and filters. */
  performances?: SegmentPerformancesResponse
  versions?: SegmentVersions
}

export interface SegmentAnswersState {
  /** Undefined until both have answered or failed. What failed is missing. */
  answers: SegmentAnswers | undefined
  isFetching: boolean
  isError: boolean
  /** The own times failed to load. */
  timesFailed: boolean
  /** There is no public offer: it failed to load, or an older server does not say what there are times for. */
  versionsFailed: boolean
  /** Loads again what failed. */
  retry: () => void
}

/**
 * Own times and versions of a segment, where everything to choose from comes
 * from. They change together: while one of them reloads, or after one failed,
 * the last answers that belonged together stay.
 */
export function useSegmentAnswers(segmentId: string, viewerId?: string): SegmentAnswersState {
  const times = useQuery({
    queryKey: ['segment-performances', segmentId, viewerId],
    queryFn: () => fetchSegmentPerformances(segmentId),
    enabled: !!segmentId && !!viewerId,
  })
  const periods = useQuery({ ...segmentPeriodsQuery(segmentId, viewerId), enabled: !!segmentId })
  const queries = viewerId ? [times, periods] : [periods]
  const isFetching = queries.some(query => query.isFetching)
  const isError = queries.some(query => query.isError)

  const key = `${segmentId}/${viewerId ?? ''}`
  const last = useRef<{ key: string; complete: boolean; answers: SegmentAnswers }>(undefined)
  if (last.current?.key !== key) last.current = undefined
  const complete = queries.every(query => !!query.data)
  const known = last.current
  const changed = known?.answers.performances !== times.data || known?.answers.versions !== periods.data
  const usable = complete
    ? !known?.complete || (!isFetching && !isError)
    : !known && queries.every(query => query.data || query.isError)
  if (usable && (!known || changed)) {
    last.current = { key, complete, answers: { performances: times.data, versions: periods.data } }
  }
  const versionsFailed = periods.isError || (!!periods.data && !Array.isArray(periods.data.sports))
  return {
    answers: last.current?.answers,
    isFetching,
    isError,
    timesFailed: !!viewerId && times.isError,
    versionsFailed,
    retry: () => {
      if (times.isError) void times.refetch()
      if (versionsFailed) void periods.refetch()
    },
  }
}

interface ShownTimes {
  key: string
  query: string
  /** The answer the times are taken from. */
  source: SegmentPerformance[]
  times: SegmentPerformance[]
  versions?: SegmentVersions['versions']
}

export interface OwnTimesState {
  /** The own times of the selection with their ranks in it. Undefined until they have arrived. */
  times: ComparedPerformance[] | undefined
  versionChanges: number[]
  versionStarts: number[]
  /** Whether a period or a filter applies. */
  isFiltered: boolean
  /** The times shown still belong to the period and filters chosen before. */
  isOutdated: boolean
  isFetching: boolean
  isError: boolean
  /** The server answered without applying the filters. */
  ignoresFilters: boolean
  retry: () => void
}

interface OwnTimesOptions {
  segmentId: string
  viewerId?: string
  loaded: SegmentAnswersState
  resolved: ResolvedSelection | null
  sources: SelectionSources | null
  /** False for what stands next to the leaderboard, where the gear has no effect. */
  withGear: boolean
}

/** The own times of a selection. Period and filters are a request of their own, as they decide the ranks. */
export function useOwnTimes({
  segmentId,
  viewerId,
  loaded,
  resolved,
  sources,
  withGear,
}: OwnTimesOptions): OwnTimesState {
  const query = resolved ? performancesQuery(resolved, withGear) : {}
  const { from, to, ...filters } = query
  const { performances, versions } = loaded.answers ?? {}
  const all = performances?.performances
  const isFiltered = Object.keys(query).length > 0
  const asks = isFiltered && !!viewerId && !(all && withoutRanks(all))
  const filtered = useQuery({
    queryKey: ['segment-performances', segmentId, viewerId, query],
    queryFn: ({ signal }) => fetchSegmentPerformances(segmentId, query, signal),
    enabled: asks,
  })
  const ignoresFilters = asks && !!filtered.data && !filtered.data.filterable && Object.keys(filters).length > 0
  const isFetching = asks && filtered.isFetching
  const isError = asks && filtered.isError

  const key = `${segmentId}/${viewerId ?? ''}`
  const wanted = JSON.stringify(query)
  const last = useRef<ShownTimes>(undefined)
  if (last.current?.key !== key) last.current = undefined
  let source = all
  if (asks) source = ignoresFilters ? undefined : filtered.data?.performances
  const known = last.current
  const changed = known?.source !== source || known?.query !== wanted || known?.versions !== versions?.versions
  // An answer read again waits for the versions that are read again with it.
  const settled = !loaded.isFetching && !loaded.isError && !isFetching && !isError
  if (resolved && source && changed && (known?.query !== wanted || settled)) {
    const times = withoutRanks(source) ? filterByDateRange(source, { from, to }) : source
    last.current = { key, query: wanted, source, times, versions: versions?.versions }
  }
  const shown = last.current
  const selection = resolved?.selection
  const times = useMemo(() => {
    if (!shown || !sources || !selection) return undefined
    const hasRanking = !isImportedLift(sources.segment)
    return shown.times.filter(isSelected(sources, selection)).map(time => comparePerformance(time, hasRanking))
  }, [shown, sources, selection])
  const periods = shown?.versions
  return {
    times,
    versionChanges: useMemo(() => (periods ? versionChangesOf(periods) : NO_CHANGES), [periods]),
    versionStarts: useMemo(() => (periods ? versionStartsOf(periods) : NO_CHANGES), [periods]),
    isFiltered,
    isOutdated: !!shown && shown.query !== wanted,
    isFetching,
    isError,
    ignoresFilters,
    retry: () => {
      if (isError) void filtered.refetch()
    },
  }
}
