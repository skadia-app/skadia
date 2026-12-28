import { useQuery } from '@tanstack/react-query'
import { useMemo, useRef, useState } from 'react'
import {
  fetchSegmentPerformances,
  fetchSegmentVersions,
  type Segment,
  type SegmentPerformance,
  type SegmentVersions,
} from '@/api/segments'
import { addDays, knownZone } from '@/lib/accountDay'
import { normTz } from '@/lib/format'
import { segmentHasDirection } from '@/lib/segmentDirection'
import { browserTimeZone, zonedLocalToInstant } from '@/lib/taskSchedule'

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
  segment?: Pick<Segment, 'segment_type' | 'course_kind'>
  dateFrom?: string
  dateTo?: string
}

export type ComparedPerformance = SegmentPerformance & { comparable: boolean }

export interface UseSegmentPerformancesResult {
  allPerformances: ComparedPerformance[]
  visiblePerformances: ComparedPerformance[]
  versionChanges: number[]
  versionStarts: number[]
  totalActivitiesInSelection: number
  sportOptions: PerformanceSportOption[]
  selectedSport: string | null
  selectSport: (sport: string) => void
  directionOptions: PerformanceDirectionOption[]
  selectedDirection: PerformanceDirection | null
  selectDirection: (direction: PerformanceDirection) => void
  isLoading: boolean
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

/** The dates are days of the activity, as the list shows them, not of the browser. */
function filterByDateRange(
  performances: ComparedPerformance[],
  dateFrom?: string,
  dateTo?: string,
): ComparedPerformance[] {
  if (!dateFrom && !dateTo) return performances
  const boundsByZone = new Map<string, [from: number, until: number]>()
  return performances.filter(p => {
    const zone = knownZone(normTz(p.timezone)) ?? browserTimeZone()
    let bounds = boundsByZone.get(zone)
    if (!bounds) {
      bounds = [
        dateFrom ? zonedLocalToInstant(dateFrom, '00:00', zone).getTime() : -Infinity,
        dateTo ? zonedLocalToInstant(addDays(dateTo, 1), '00:00', zone).getTime() : Infinity,
      ]
      boundsByZone.set(zone, bounds)
    }
    const ts = Date.parse(p.started_at)
    return ts >= bounds[0] && ts < bounds[1]
  })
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

const NO_RIDES: ComparedPerformance[] = []
const NO_CHANGES: number[] = []

// The comparison and the version list share one request per viewer.
export function segmentPeriodsQuery(segmentId: string, viewerId?: string) {
  return {
    queryKey: ['segment-versions', segmentId, viewerId, 'periods'],
    queryFn: () => fetchSegmentVersions(segmentId),
  }
}

interface ShownResults {
  key: string
  rides: SegmentPerformance[] | undefined
  versions: SegmentVersions['versions']
}

/**
 * Marks and lines change together: while one of the two queries reloads, or
 * after it failed, the last pair that belonged together stays.
 */
function useSegmentResults(segmentId: string, viewerId?: string) {
  const enabled = !!segmentId
  const times = useQuery({
    queryKey: ['segment-performances', segmentId, viewerId],
    queryFn: () => fetchSegmentPerformances(segmentId),
    enabled,
  })
  const periods = useQuery({ ...segmentPeriodsQuery(segmentId, viewerId), enabled })
  const isFetching = times.isFetching || periods.isFetching
  const isError = times.isError || periods.isError

  const key = `${segmentId}/${viewerId ?? ''}`
  const last = useRef<ShownResults | null>(null)
  if (times.data && periods.data && (last.current?.key !== key || (!isFetching && !isError))) {
    last.current = { key, rides: times.data.performances, versions: periods.data.versions }
  }
  const shown = last.current?.key === key ? last.current : null
  const rides = shown?.rides
  const versions = shown?.versions
  return {
    allPerformances: useMemo(
      () => rides?.map((p): ComparedPerformance => ({ ...p, comparable: p.comparable !== false })) ?? NO_RIDES,
      [rides],
    ),
    versionChanges: useMemo(() => (versions ? versionChangesOf(versions) : NO_CHANGES), [versions]),
    versionStarts: useMemo(() => (versions ? versionStartsOf(versions) : NO_CHANGES), [versions]),
    isLoading: !shown && (times.isLoading || periods.isLoading),
    isFetching,
    isError,
    refetch: () => {
      void times.refetch()
      void periods.refetch()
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
    /** A ride of the chosen direction. After the segment is reversed, the choice stays on the same rides. */
    directionRideId: string | null
  }>({ segmentId, sport: null, direction: null, directionRideId: null })

  const { allPerformances, versionChanges, versionStarts, ...queryState } = useSegmentResults(segmentId, viewerId)
  const hasDirection = segmentHasDirection(segment)

  const dateFilteredPerformances = useMemo(
    () => filterByDateRange(allPerformances, dateFrom, dateTo),
    [allPerformances, dateFrom, dateTo],
  )

  const sportOptions = useMemo(
    () => buildSportOptions(allPerformances, dateFilteredPerformances),
    [allPerformances, dateFilteredPerformances],
  )

  const chosenSport = selection.segmentId === segmentId ? selection.sport : null
  const directionRide =
    selection.segmentId === segmentId ? allPerformances.find(p => p.id === selection.directionRideId) : undefined
  const storedDirection = selection.segmentId === segmentId ? selection.direction : null
  const chosenDirection = directionRide ? performanceDirection(directionRide) : storedDirection

  const defaultSport = sportOptions[0]?.sport ?? null
  const chosenSportAvailable = chosenSport !== null && sportOptions.some(o => o.sport === chosenSport)
  const selectedSport = chosenSportAvailable ? chosenSport : defaultSport

  const directionOptions = useMemo(
    () => buildDirectionOptions(allPerformances, dateFilteredPerformances, selectedSport, hasDirection),
    [allPerformances, dateFilteredPerformances, selectedSport, hasDirection],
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

  const matchesSelection = (perf: SegmentPerformance) => {
    if (selectedSport !== null && performanceSportKey(perf) !== selectedSport) return false
    if (hasDirection && selectedDirection !== null && performanceDirection(perf) !== selectedDirection) return false
    return true
  }

  const totalActivitiesInSelection = useMemo(() => {
    const ids = new Set<string>()
    for (const perf of allPerformances) {
      if (matchesSelection(perf)) ids.add(perf.activity_id)
    }
    return ids.size
  }, [allPerformances, selectedSport, selectedDirection, hasDirection])

  const visiblePerformances = useMemo(() => {
    if (selectedSport === null) return []
    return dateFilteredPerformances.filter(matchesSelection)
  }, [dateFilteredPerformances, selectedSport, selectedDirection, hasDirection])

  const selectSport = (sport: string) => {
    setSelection(prev => ({
      segmentId,
      sport,
      direction: prev.segmentId === segmentId ? prev.direction : null,
      directionRideId: prev.segmentId === segmentId ? prev.directionRideId : null,
    }))
  }

  const selectDirection = (direction: PerformanceDirection) => {
    const ride = allPerformances.find(
      p => performanceSportKey(p) === selectedSport && performanceDirection(p) === direction,
    )
    setSelection({
      segmentId,
      // A chosen sport that is gone would keep overriding the direction.
      sport: chosenSportAvailable ? chosenSport : null,
      direction,
      directionRideId: ride?.id ?? null,
    })
  }

  return {
    allPerformances,
    visiblePerformances,
    versionChanges,
    versionStarts,
    totalActivitiesInSelection,
    sportOptions,
    selectedSport,
    selectSport,
    directionOptions,
    selectedDirection,
    selectDirection,
    ...queryState,
  }
}
