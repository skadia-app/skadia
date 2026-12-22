import type { RouteSegment, RouteWaypoint } from '@/api/routes'
import { assignWaypointTypes, segmentsInWaypointOrder } from './geometry'
import { legFailureError, type LegFailure, type RouteCalculationError } from './routingErrors'
import type { RoutePlannerState } from './state'
import { mergeSegmentStatsForState, pairKey, segmentKey, type RouteStats } from './stats'

/**
 * A leg waiting for its line. The token stands for one pair of places and one
 * set of routing settings: whoever changes either of them gives the leg a new
 * token, and an answer only counts for a state that still holds its token.
 */
export interface PendingLeg {
  token: symbol
  /** The current line ends at an earlier place of a waypoint, so it must not stay when the request fails. */
  lineStale: boolean
}

export const legKey = (from: RouteWaypoint, to: RouteWaypoint) => pairKey(from.id, to.id)

/** The legs of a route in travel order, as keys of the records of the state. */
export const legKeys = (waypoints: RouteWaypoint[]) => waypoints.slice(1).map((to, i) => legKey(waypoints[i], to))

function without<T>(record: Record<string, T>, keys: ReadonlySet<string>): Record<string, T> {
  return Object.fromEntries(Object.entries(record).filter(([key]) => !keys.has(key)))
}

/** The way details of the whole route, or null unless they are known for every routed segment. */
function completeStats(segments: RouteSegment[], cache: RoutePlannerState['statsCache']): RouteStats | null {
  const complete = segments.every(segment => segment.mode === 'offroad' || cache[segmentKey(segment)])
  return complete ? mergeSegmentStatsForState(segments, cache) : null
}

/** Drops the lines of legs. Way details of the whole route point into its line, so they change with it. */
function withoutLines(s: RoutePlannerState, keys: ReadonlySet<string>, waypoints = s.waypoints): RoutePlannerState {
  const kept = s.segments.filter(segment => !keys.has(segmentKey(segment)))
  const segments = segmentsInWaypointOrder(kept, waypoints)
  if (segments.length === s.segments.length && segments.every((segment, i) => segment === s.segments[i])) return s
  const statsCache = without(s.statsCache, keys)
  return { ...s, segments, statsCache, routeStats: completeStats(segments, statsCache) }
}

/** The error of a saved line refers to that line and its waypoints. */
function withoutSavedLineError(s: RoutePlannerState): RoutePlannerState {
  return s.calculationError?.kind === 'routing' ? { ...s, calculationError: null } : s
}

/** Ends the work on legs and forgets their failures. */
export function withoutLegWork(s: RoutePlannerState, keys: string[]): RoutePlannerState {
  const ended = new Set(keys)
  return { ...s, pendingLegs: without(s.pendingLegs, ended), failedLegs: without(s.failedLegs, ended) }
}

/** Another list of waypoints. Legs whose two waypoints no longer follow each other are dropped. */
export function withWaypoints(s: RoutePlannerState, waypoints: RouteWaypoint[]): RoutePlannerState {
  const kept = new Set(legKeys(waypoints))
  const gone = legKeys(s.waypoints).filter(key => !kept.has(key))
  const next = withoutLines(withoutLegWork(s, gone), new Set(gone), waypoints)
  return { ...withoutSavedLineError(next), waypoints: assignWaypointTypes(waypoints) }
}

/** The state with a new line for a leg, which ends the work on it. */
export function withLeg(s: RoutePlannerState, segment: RouteSegment): RoutePlannerState {
  const key = segmentKey(segment)
  const segments = s.segments.some(other => segmentKey(other) === key)
    ? s.segments.map(other => (segmentKey(other) === key ? segment : other))
    : segmentsInWaypointOrder([...s.segments, segment], s.waypoints)
  return { ...withoutSavedLineError(withoutLegWork(s, [key])), segments }
}

/** Whether a leg is waiting for its line or has failed, as shown to the user. */
export function hasOpenLegs(s: RoutePlannerState): boolean {
  return Object.keys(s.pendingLegs).length > 0 || Object.values(s.failedLegs).some(failure => !failure.dismissed)
}

/** Hides the failures. They stay known, since their legs do not match the current settings. */
export function withDismissedFailures(s: RoutePlannerState): RoutePlannerState {
  const dismissed = Object.entries(s.failedLegs).map(([key, failure]) => [key, { ...failure, dismissed: true }])
  return { ...s, failedLegs: Object.fromEntries(dismissed), calculationError: null }
}

/** Calculates the legs again whose failure is shown. */
export function withRetriedLegs(s: RoutePlannerState): RoutePlannerState {
  return withPendingLegs(
    s,
    Object.keys(s.failedLegs).filter(key => !s.failedLegs[key].dismissed),
  )
}

/** Lets legs be calculated, in the same change of the state that makes it necessary. */
export function withPendingLegs(s: RoutePlannerState, keys: string[], lineStale = false): RoutePlannerState {
  if (keys.length === 0) return s
  const pendingLegs = { ...s.pendingLegs }
  for (const key of keys) {
    pendingLegs[key] = { token: Symbol(), lineStale: lineStale || (s.pendingLegs[key]?.lineStale ?? false) }
  }
  return { ...s, pendingLegs, failedLegs: without(s.failedLegs, new Set(keys)), calculationError: null }
}

const isPending = (s: RoutePlannerState, key: string, token: symbol) => s.pendingLegs[key]?.token === token

/** The state with the calculated line of a leg, unless the leg no longer waits for this answer. */
export function withRoutedLeg(
  s: RoutePlannerState,
  token: symbol,
  segment: RouteSegment,
  stats: RouteStats | null,
): RoutePlannerState {
  const key = segmentKey(segment)
  if (!isPending(s, key, token)) return s
  const next = withLeg(s, segment)

  const statsCache = without(s.statsCache, new Set([key]))
  if (stats) statsCache[key] = stats
  const finished = Object.keys(next.pendingLegs).length + Object.keys(next.failedLegs).length === 0
  return {
    ...next,
    statsCache,
    // Saved routes carry only aggregate enrichment. Keep it until the segment
    // cache covers the whole route, otherwise an edit hides the untouched legs.
    routeStats: completeStats(next.segments, statsCache) ?? s.routeStats,
    dirtyEngines: finished ? { ...s.dirtyEngines, [s.routingEngine]: false } : s.dirtyEngines,
  }
}

/** The state after a failed calculation, unless the leg no longer waits for this answer. */
export function withFailedLeg(
  s: RoutePlannerState,
  key: string,
  token: symbol,
  failure: Omit<LegFailure, 'engine'>,
): RoutePlannerState {
  if (!isPending(s, key, token)) return s
  const next = withoutLegWork(s, [key])
  const failedLegs = { ...next.failedLegs, [key]: { ...failure, engine: s.routingEngine } }
  return { ...(s.pendingLegs[key].lineStale ? withoutLines(next, new Set([key])) : next), failedLegs }
}

/** Why the route has gaps or an old line: its failed legs, else the error of another calculation. */
export function calculationErrorOf(s: RoutePlannerState): RouteCalculationError | null {
  const failed = s.waypoints.slice(1).flatMap((to, i) => {
    const from = s.waypoints[i]
    const failure = s.failedLegs[legKey(from, to)]
    return failure && !failure.dismissed ? [{ from, to, failure }] : []
  })
  return legFailureError(failed) ?? s.calculationError
}
