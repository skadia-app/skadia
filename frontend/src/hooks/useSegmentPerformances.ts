import { useQuery } from '@tanstack/react-query'
import { useMemo, useRef, useState } from 'react'
import {
  fetchSegmentPerformances,
  fetchSegmentVersions,
  isImportedLift,
  type Segment,
  type SegmentPerformance,
  type SegmentVersions,
} from '@/api/segments'
import { segmentHasDirection } from '@/lib/segmentDirection'
import { type ComparedPerformance, comparePerformance, performanceDay, withoutRanks } from '@/lib/segmentOwnTimes'

export type PerformanceDirection = 'forward' | 'reverse'

export interface PerformanceSportOption {
  sport: string
  totalCount: number
  filteredCount: number
  latestStartedAtMs: number
}

export interface PerformanceDirectionOption {
  direction: PerformanceDirection
  totalCount: number
  filteredCount: number
}

export interface UseSegmentPerformancesOptions {
  segmentId: string
  viewerId?: string
  segment?: Pick<Segment, 'segment_type' | 'course_kind' | 'osm_lift_id'>
  dateFrom?: string
  dateTo?: string
}

export interface UseSegmentPerformancesResult {
  /** Whether there are own times at all, whatever the period. Undefined until that is known. */
  hasOwnTimes: boolean | undefined
  /** The times of the selection in the period, with their ranks in it. */
  visiblePerformances: ComparedPerformance[]
  versionChanges: number[]
  versionStarts: number[]
  sportOptions: PerformanceSportOption[]
  selectedSport: string | null
  selectSport: (sport: string) => void
  directionOptions: PerformanceDirectionOption[]
  selectedDirection: PerformanceDirection | null
  selectDirection: (direction: PerformanceDirection) => void
  /** Selects both at once. Without a direction the more frequent own one of the sport applies. */
  selectRides: (sport: string, direction?: PerformanceDirection) => void
  /** Whether the times of a period have arrived. */
  hasResults: boolean
  isLoading: boolean
  /** The times shown still belong to the period chosen before. */
  isOutdated: boolean
  isFetching: boolean
  isError: boolean
  refetch: () => void
}

function performanceSportKey(perf: Pick<SegmentPerformance, 'leaderboard_sport_type' | 'sport_type'>): string {
  return perf.leaderboard_sport_type || perf.sport_type
}

function performanceDirection(perf: Pick<SegmentPerformance, 'is_reverse'>): PerformanceDirection {
  return perf.is_reverse ? 'reverse' : 'forward'
}

/** For an older server, which ignores the period. The dates are days of the activity, as the list shows them. */
function filterByDateRange(times: SegmentPerformance[], { from, to }: Period): SegmentPerformance[] {
  if (!from && !to) return times
  return times.filter(time => {
    const day = performanceDay(time)
    return (!from || day >= from) && (!to || day <= to)
  })
}

/** The same pass keeps its activity and start, while another copy with another id can be shown after a reversal. */
type Pass = Pick<SegmentPerformance, 'id' | 'activity_id' | 'traversal_started_at'>

function isSamePass(a: Pass, b: Pass): boolean {
  if (!a.traversal_started_at || !b.traversal_started_at) return a.id === b.id
  return a.activity_id === b.activity_id && Date.parse(a.traversal_started_at) === Date.parse(b.traversal_started_at)
}

// Sport options and default are computed from ALL own times (no date filter);
// the date filter updates only the counts and visible content.
function buildSportOptions(
  allPerformances: SegmentPerformance[],
  dateFilteredPerformances: SegmentPerformance[],
): PerformanceSportOption[] {
  const bySport = new Map<string, PerformanceSportOption>()
  for (const perf of allPerformances) {
    const sport = performanceSportKey(perf)
    const parsedMs = new Date(perf.started_at).getTime()
    const startedMs = Number.isNaN(parsedMs) ? 0 : parsedMs
    const existing = bySport.get(sport)
    if (existing) {
      existing.totalCount += 1
      existing.latestStartedAtMs = Math.max(existing.latestStartedAtMs, startedMs)
    } else {
      bySport.set(sport, { sport, totalCount: 1, filteredCount: 0, latestStartedAtMs: startedMs })
    }
  }
  for (const perf of dateFilteredPerformances) {
    const entry = bySport.get(performanceSportKey(perf))
    if (entry) entry.filteredCount += 1
  }
  return [...bySport.values()].sort(
    (a, b) =>
      b.totalCount - a.totalCount || b.latestStartedAtMs - a.latestStartedAtMs || a.sport.localeCompare(b.sport),
  )
}

function countDirectionsForSport(
  performances: SegmentPerformance[],
  sport: string,
): { forward: number; reverse: number } {
  let forward = 0
  let reverse = 0
  for (const perf of performances) {
    if (performanceSportKey(perf) !== sport) continue
    if (perf.is_reverse) reverse += 1
    else forward += 1
  }
  return { forward, reverse }
}

function buildDirectionOptions(
  allPerformances: SegmentPerformance[],
  dateFilteredPerformances: SegmentPerformance[],
  selectedSport: string | null,
  hasDirection: boolean,
): PerformanceDirectionOption[] {
  if (!hasDirection || selectedSport === null) return []
  const allCounts = countDirectionsForSport(allPerformances, selectedSport)
  const filteredCounts = countDirectionsForSport(dateFilteredPerformances, selectedSport)
  const options: PerformanceDirectionOption[] = []
  if (allCounts.forward > 0) {
    options.push({ direction: 'forward', totalCount: allCounts.forward, filteredCount: filteredCounts.forward })
  }
  if (allCounts.reverse > 0) {
    options.push({ direction: 'reverse', totalCount: allCounts.reverse, filteredCount: filteredCounts.reverse })
  }
  return options
}

function pickDefaultDirection(
  options: PerformanceDirectionOption[],
  hasDirection: boolean,
): PerformanceDirection | null {
  if (!hasDirection || options.length === 0) return null
  if (options.length === 1) return options[0].direction
  const forward = options.find(o => o.direction === 'forward')
  const reverse = options.find(o => o.direction === 'reverse')
  // On a tie, prefer today's course direction ('forward').
  return reverse && (!forward || reverse.totalCount > forward.totalCount) ? 'reverse' : 'forward'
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

const NO_RIDES: SegmentPerformance[] = []
const NO_CHANGES: number[] = []

// The comparison and the version list share one request per viewer.
export function segmentPeriodsQuery(segmentId: string, viewerId?: string) {
  return {
    queryKey: ['segment-versions', segmentId, viewerId, 'periods'],
    queryFn: () => fetchSegmentVersions(segmentId),
  }
}

interface Period {
  from?: string
  to?: string
}

interface OwnResults {
  key: string
  /** Of all time: what can be chosen and what is chosen at first come from these. */
  rides: SegmentPerformance[]
  versions: SegmentVersions['versions']
}

interface PeriodResults extends OwnResults {
  period: string
  /** The answer the rides are taken from. */
  source: SegmentPerformance[]
}

/**
 * Marks and lines change together: while one of the queries reloads, or after
 * one failed, the last results that belonged together stay.
 */
function useSegmentResults(segmentId: string, { from, to }: Period, viewerId?: string) {
  const enabled = !!segmentId && !!viewerId
  const times = useQuery({
    queryKey: ['segment-performances', segmentId, viewerId],
    queryFn: () => fetchSegmentPerformances(segmentId),
    enabled,
  })
  const periods = useQuery({ ...segmentPeriodsQuery(segmentId, viewerId), enabled })
  const all = times.data?.performances
  const asksForPeriod = !!(from || to) && !(all && withoutRanks(all))
  const inPeriod = useQuery({
    queryKey: ['segment-performances', segmentId, viewerId, { from, to }],
    queryFn: () => fetchSegmentPerformances(segmentId, { from, to }),
    enabled: enabled && asksForPeriod,
  })
  const queries = asksForPeriod ? [times, periods, inPeriod] : [times, periods]
  const isFetching = queries.some(query => query.isFetching)
  const isError = queries.some(query => query.isError)

  const key = `${segmentId}/${viewerId ?? ''}`
  const period = `${from ?? ''}/${to ?? ''}`
  const last = useRef<{ own?: OwnResults; shown?: PeriodResults }>({})
  if (last.current.own?.key !== key) last.current = {}
  if (all && periods.data) {
    const settled = !isFetching && !isError
    const own = { key, rides: all, versions: periods.data.versions }
    if (!last.current.own || settled) last.current.own = own
    const { shown } = last.current
    const source = asksForPeriod ? inPeriod.data?.performances : all
    const changed = shown?.source !== source || shown?.period !== period || shown?.versions !== own.versions
    if (source && changed && (!shown || settled)) {
      const rides = withoutRanks(source) ? filterByDateRange(source, { from, to }) : source
      last.current.shown = { ...own, rides, period, source }
    }
  }
  const { own, shown } = last.current
  const versions = shown?.versions
  return {
    ownRides: own?.rides,
    periodRides: shown?.rides ?? NO_RIDES,
    versionChanges: useMemo(() => (versions ? versionChangesOf(versions) : NO_CHANGES), [versions]),
    versionStarts: useMemo(() => (versions ? versionStartsOf(versions) : NO_CHANGES), [versions]),
    hasResults: !!shown,
    isLoading: enabled && !shown && !isError,
    isOutdated: !!shown && shown.period !== period,
    isFetching,
    isError,
    refetch: () => {
      for (const query of queries) void query.refetch()
    },
  }
}

export function useSegmentPerformances({
  segmentId,
  viewerId,
  segment,
  dateFrom,
  dateTo,
}: UseSegmentPerformancesOptions): UseSegmentPerformancesResult {
  const [selection, setSelection] = useState<{
    segmentId: string
    sport: string | null
    direction: PerformanceDirection | null
    /** A pass in the chosen direction. After the segment is reversed, the choice stays on the same rides. */
    directionPass: Pass | null
  }>({ segmentId, sport: null, direction: null, directionPass: null })

  const { ownRides, periodRides, versionChanges, versionStarts, ...queryState } = useSegmentResults(
    segmentId,
    { from: dateFrom, to: dateTo },
    viewerId,
  )
  const allRides = ownRides ?? NO_RIDES
  const hasDirection = segmentHasDirection(segment)
  const hasRanking = !segment || !isImportedLift(segment)

  const sportOptions = useMemo(() => buildSportOptions(allRides, periodRides), [allRides, periodRides])

  const chosen = selection.segmentId === segmentId ? selection : null
  const chosenSport = chosen?.sport ?? null
  const pass = chosen?.directionPass
  const directionRide = pass ? allRides.find(ride => isSamePass(ride, pass)) : undefined
  const chosenDirection = directionRide ? performanceDirection(directionRide) : (chosen?.direction ?? null)

  const defaultSport = sportOptions[0]?.sport ?? null
  const chosenSportAvailable = chosenSport !== null && sportOptions.some(o => o.sport === chosenSport)
  const selectedSport = chosenSportAvailable ? chosenSport : defaultSport

  const directionOptions = useMemo(
    () => buildDirectionOptions(allRides, periodRides, selectedSport, hasDirection),
    [allRides, periodRides, selectedSport, hasDirection],
  )

  const defaultDirection = useMemo(
    () => pickDefaultDirection(directionOptions, hasDirection),
    [directionOptions, hasDirection],
  )

  // If a previously chosen sport disappeared (e.g. after recalculation), reset
  // direction to the default for the fallback sport as well.
  const sportFellBack = chosenSport !== null && !chosenSportAvailable
  const selectedDirection: PerformanceDirection | null = !hasDirection
    ? null
    : !sportFellBack && chosenDirection !== null && directionOptions.some(o => o.direction === chosenDirection)
      ? chosenDirection
      : defaultDirection

  const visiblePerformances = useMemo(() => {
    if (selectedSport === null) return []
    return periodRides
      .filter(
        ride =>
          performanceSportKey(ride) === selectedSport &&
          (selectedDirection === null || performanceDirection(ride) === selectedDirection),
      )
      .map(ride => comparePerformance(ride, hasRanking))
  }, [periodRides, selectedSport, selectedDirection, hasRanking])

  const selectSport = (sport: string) => {
    setSelection({
      segmentId,
      sport,
      direction: chosen?.direction ?? null,
      directionPass: chosen?.directionPass ?? null,
    })
  }

  const selectRides = (sport: string | null, direction?: PerformanceDirection) => {
    const ride = allRides.find(
      p => performanceSportKey(p) === (sport ?? selectedSport) && performanceDirection(p) === direction,
    )
    setSelection({ segmentId, sport, direction: direction ?? null, directionPass: ride ?? null })
  }

  // A chosen sport that is gone would keep overriding the direction.
  const selectDirection = (direction: PerformanceDirection) =>
    selectRides(chosenSportAvailable ? chosenSport : null, direction)

  return {
    hasOwnTimes: ownRides && ownRides.length > 0,
    visiblePerformances,
    versionChanges,
    versionStarts,
    sportOptions,
    selectedSport,
    selectSport,
    directionOptions,
    selectedDirection,
    selectDirection,
    selectRides,
    ...queryState,
  }
}
