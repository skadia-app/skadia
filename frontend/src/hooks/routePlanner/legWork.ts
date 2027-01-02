import type { RouteSegment, RouteWaypoint } from '@/api/routes'
import { assignWaypointTypes, drawnSegment, isDrawn, segmentsInWaypointOrder, type ControlPoint } from './geometry'
import { isGpxOriginal, needsElevationFill } from './legElevations'
import { legFailureError, type LegFailure, type RouteCalculationError } from './routingErrors'
import { plannerProfile, type RoutePlannerState } from './state'
import { mergeSegmentStatsForState, pairKey, segmentKey, withReplacedLine, type RouteStats } from './stats'

/**
 * A leg waiting for its line, or for the elevations of the line it has. The
 * token stands for one pair of places and one set of routing settings, or for
 * one line: whoever changes them gives the leg a new token, and an answer only
 * counts for a state that still holds its token.
 */
export interface PendingLeg {
  token: symbol
  work: 'route' | 'elevation'
  /** The current line ends at an earlier place of a waypoint, so it must not stay when the request fails. */
  lineStale: boolean
  /** The current line still needs its elevations when it stays. */
  elevationsDue: boolean
  /** True when the user explicitly confirmed replacing an original GPX leg. */
  replacesOriginal?: boolean
}

export const legKey = (from: RouteWaypoint, to: RouteWaypoint) => pairKey(from.id, to.id)

/** The legs of a route in travel order, as keys of the records of the state. */
export const legKeys = (waypoints: RouteWaypoint[]) => waypoints.slice(1).map((to, i) => legKey(waypoints[i], to))

/** The legs of a route that have no line, not even an old one. */
export function legKeysWithoutLine({ waypoints, segments }: RoutePlannerState): string[] {
  const present = new Set(segments.map(segmentKey))
  return legKeys(waypoints).filter(key => !present.has(key))
}

function without<T>(record: Record<string, T>, keys: ReadonlySet<string>): Record<string, T> {
  return Object.fromEntries(Object.entries(record).filter(([key]) => !keys.has(key)))
}

/** The way details of the whole route, or null unless they are known for every routed segment. */
function completeStats(segments: RouteSegment[], cache: RoutePlannerState['statsCache']): RouteStats | null {
  const complete = segments.every(segment => isDrawn(segment) || cache[segmentKey(segment)])
  return complete ? mergeSegmentStatsForState(segments, cache) : null
}

/** Drops the lines of legs. Way details of the whole route point into its line, so they change with it. */
function withoutLines(s: RoutePlannerState, keys: ReadonlySet<string>, waypoints = s.waypoints): RoutePlannerState {
  const kept = s.segments.filter(segment => !keys.has(segmentKey(segment)))
  const segments = segmentsInWaypointOrder(kept, waypoints)
  if (segments.length === s.segments.length && segments.every((segment, i) => segment === s.segments[i])) return s
  const statsCache = without(s.statsCache, keys)
  return {
    ...s,
    segments,
    statsCache,
    pathBans: s.pathBans && without(s.pathBans, keys),
    routeStats: completeStats(segments, statsCache),
  }
}

/** The error of a saved line refers to that line and its waypoints. */
function withoutSavedLineError(s: RoutePlannerState): RoutePlannerState {
  return s.calculationError?.kind === 'routing' ? { ...s, calculationError: null } : s
}

/** Ends the work on legs and forgets their failures. */
function withoutLegWork(s: RoutePlannerState, keys: string[]): RoutePlannerState {
  const ended = new Set(keys)
  return { ...s, pendingLegs: without(s.pendingLegs, ended), failedLegs: without(s.failedLegs, ended) }
}

/** Whether a leg waits for its line, or any leg does. */
export function isRouting(s: RoutePlannerState, key?: string): boolean {
  if (key !== undefined) return s.pendingLegs[key]?.work === 'route'
  return Object.values(s.pendingLegs).some(leg => leg.work === 'route')
}

export const hasPendingLegs = (s: RoutePlannerState) => Object.keys(s.pendingLegs).length > 0

/** Whether lines or elevations are still to come. Saving now would keep the gaps. */
export const isIncomplete = (s: RoutePlannerState) => hasPendingLegs(s) || s.pendingFill !== null

/** Switching tools abandons the current history. Only a complete, current line may replace it. */
export function hasUnresolvedLine(s: RoutePlannerState): boolean {
  return (
    isIncomplete(s) ||
    !!s.calculationError ||
    Object.keys(s.failedLegs).length > 0 ||
    s.dirtyEngines[s.routingEngine] ||
    legKeysWithoutLine(s).length > 0
  )
}

/** When no leg waits for its line or has failed, all lines fit the settings of the current router. */
function withSettledRouter(s: RoutePlannerState): RoutePlannerState {
  if (!s.dirtyEngines[s.routingEngine] || isRouting(s) || Object.keys(s.failedLegs).length > 0) return s
  return { ...s, dirtyEngines: { ...s.dirtyEngines, [s.routingEngine]: false } }
}

/** Another list of waypoints. Legs whose two waypoints no longer follow each other are dropped. */
export function withWaypoints(s: RoutePlannerState, waypoints: RouteWaypoint[]): RoutePlannerState {
  const kept = new Set(legKeys(waypoints))
  const gone = legKeys(s.waypoints).filter(key => !kept.has(key))
  const next = withoutLines(withoutLegWork(s, gone), new Set(gone), waypoints)
  return withSettledRouter({ ...withoutSavedLineError(next), waypoints: assignWaypointTypes(waypoints) })
}

/** The state with a new line for a leg, which ends the work on it. */
export function withLeg(s: RoutePlannerState, segment: RouteSegment): RoutePlannerState {
  const key = segmentKey(segment)
  const segments = s.segments.some(other => segmentKey(other) === key)
    ? s.segments.map(other => (segmentKey(other) === key ? segment : other))
    : segmentsInWaypointOrder([...s.segments, segment], s.waypoints)
  return { ...withoutSavedLineError(withoutLegWork(s, [key])), segments }
}

const failedLegKeys = (s: RoutePlannerState) => Object.keys(s.failedLegs).filter(key => !s.failedLegs[key].dismissed)

/** The legs that wait for their line or have failed, as shown to the user. */
export function openLegs(s: RoutePlannerState): string[] {
  return [...Object.keys(s.pendingLegs).filter(key => isRouting(s, key)), ...failedLegKeys(s)]
}

const drawnKeys = (s: RoutePlannerState) => new Set(s.segments.filter(isDrawn).map(segmentKey))

/**
 * Hides the failures. Those of ways stay known, since their legs do not match
 * the current settings. A drawing that could not be replaced simply stays.
 */
export function withDismissedFailures(s: RoutePlannerState): RoutePlannerState {
  const failures = Object.entries(without(s.failedLegs, drawnKeys(s)))
  const failedLegs = Object.fromEntries(failures.map(([key, failure]) => [key, { ...failure, dismissed: true }]))
  return withSettledRouter({ ...s, failedLegs, calculationError: null })
}

/** Calculates the legs again whose failure is shown. */
export function withRetriedLegs(s: RoutePlannerState): RoutePlannerState {
  const keys = failedLegKeys(s)
  const confirmed = keys.filter(key => s.failedLegs[key]?.replacesOriginal)
  const regular = keys.filter(key => !s.failedLegs[key]?.replacesOriginal)
  return withPendingLegs(withPendingLegs(s, regular), confirmed, false, true)
}

/** Lets legs be calculated, in the same change of the state that makes it necessary. */
export function withPendingLegs(
  s: RoutePlannerState,
  keys: string[],
  lineStale = false,
  replaceOriginals = false,
): RoutePlannerState {
  if (keys.length === 0) return s
  const wanted = new Set(keys)
  const originalKeys = new Set(s.segments.filter(isGpxOriginal).map(segmentKey))
  if (!replaceOriginals) for (const key of originalKeys) wanted.delete(key)
  if (!wanted.size) return s
  const pendingLegs = { ...s.pendingLegs }
  for (const key of wanted) {
    const before = s.pendingLegs[key]
    const replacesOriginal = (replaceOriginals && originalKeys.has(key)) || (before?.replacesOriginal ?? false)
    pendingLegs[key] = {
      token: Symbol(),
      work: 'route',
      lineStale: lineStale || (before?.lineStale ?? false),
      elevationsDue: before?.elevationsDue ?? false,
      ...(replacesOriginal && { replacesOriginal: true }),
    }
  }
  return { ...s, pendingLegs, failedLegs: without(s.failedLegs, wanted), calculationError: null }
}

// The elevations belong to a line, so all states with that line wait for the same answer.
const elevationTokens = new WeakMap<RouteSegment, symbol>()

function elevationToken(segment: RouteSegment): symbol {
  const token = elevationTokens.get(segment) ?? Symbol()
  elevationTokens.set(segment, token)
  return token
}

/** Lets the elevations of the current lines be loaded, in the same change of the state that brings the lines. */
export function withPendingElevations(s: RoutePlannerState, keys: string[]): RoutePlannerState {
  const wanted = new Set(keys)
  const lines = s.segments.filter(segment => !isGpxOriginal(segment) && wanted.has(segmentKey(segment)))
  if (lines.length === 0) return s
  const pendingLegs = { ...s.pendingLegs }
  for (const line of lines) {
    pendingLegs[segmentKey(line)] = {
      token: elevationToken(line),
      work: 'elevation',
      lineStale: false,
      elevationsDue: true,
    }
  }
  return { ...s, pendingLegs }
}

/** Loads the elevations of the lines that have none, unless a leg is being worked on already. */
export function withMissingElevations(s: RoutePlannerState, keys = legKeys(s.waypoints)): RoutePlannerState {
  const lacking = new Set(s.segments.filter(segment => segment.geometry && needsElevationFill(segment)).map(segmentKey))
  return withPendingElevations(
    s,
    keys.filter(key => lacking.has(key) && !s.pendingLegs[key]),
  )
}

/** Replaces the segments that are still the same as when their replacements were requested. */
export function withReplacedSegments(
  s: RoutePlannerState,
  requested: RouteSegment[],
  replacements: RouteSegment[],
): RoutePlannerState {
  const replaced = new Map(requested.map((segment, i) => [segment, replacements[i]]))
  if (!s.segments.some(segment => replaced.has(segment))) return s
  return { ...s, segments: s.segments.map(segment => replaced.get(segment) ?? segment) }
}

/**
 * Draws a leg through control points, by default straight. This replaces the
 * work on the leg and everything that belonged to its earlier line.
 */
export function withDrawnLeg(
  s: RoutePlannerState,
  ends: [RouteWaypoint, RouteWaypoint],
  points: ControlPoint[] = [],
  drawing?: Partial<RouteSegment>,
): RoutePlannerState {
  const key = legKey(...ends)
  const replacesWay = s.segments.some(segment => segmentKey(segment) === key && !isDrawn(segment))
  const next = withLeg(s, drawnSegment(ends, points, drawing))
  const statsCache = without(s.statsCache, new Set([key]))
  // The shares of a saved route still contain those of the replaced way.
  const routeStats =
    s.routeStats && !replacesWay
      ? withReplacedLine(s.routeStats, s.segments, next.segments)
      : completeStats(next.segments, statsCache)
  return withPendingElevations(withSettledRouter({ ...next, statsCache, routeStats }), [key])
}

/**
 * Two drawn legs around a waypoint that goes become one, also when no way was
 * found to replace one of them. Null for other legs.
 */
export function withJoinedDrawings(s: RoutePlannerState, idx: number): RoutePlannerState | null {
  const [before, removed, after] = [s.waypoints[idx - 1], s.waypoints[idx], s.waypoints[idx + 1]]
  if (!before || !after) return null
  const [first, second] = [legKey(before, removed), legKey(removed, after)].map(key =>
    s.segments.find(segment => segmentKey(segment) === key && isDrawn(segment) && !isRouting(s, key)),
  )
  if (!first || !second) return null
  const next = withDrawnLeg(
    withWaypoints(
      s,
      s.waypoints.filter(waypoint => waypoint !== removed),
    ),
    [before, after],
    [...(first.control_points ?? []).slice(0, -1), ...(second.control_points ?? []).slice(1)],
    { smooth: first.smooth && second.smooth },
  )
  return s.routeStats ? { ...next, routeStats: withReplacedLine(s.routeStats, s.segments, next.segments) } : next
}

/** The current drawing of a leg instead of the way that was to replace it. */
export function withKeptDrawing(s: RoutePlannerState, key: string): RoutePlannerState {
  const elevationsDue = s.pendingLegs[key]?.elevationsDue
  const kept = withSettledRouter(withoutLegWork(s, [key]))
  return elevationsDue ? withPendingElevations(kept, [key]) : kept
}

/** The keys of the drawings that a way is to replace. */
const replacedDrawings = (s: RoutePlannerState) => {
  const drawn = drawnKeys(s)
  return openLegs(s).filter(key => drawn.has(key))
}

// A pending replacement of a GPX original keeps its confirmation, but
// its old answer must not cross a change in access rules.
export function withPathBanChoice(s: RoutePlannerState, enabled: boolean): RoutePlannerState {
  if (Boolean(s.pathBans) === enabled) return s
  return {
    ...withRenewedTokens(s, new Map()),
    pathBans: enabled ? Object.fromEntries(s.segments.map(leg => [segmentKey(leg), 0])) : null,
    lineProfile: undefined,
  }
}

/** Originals keep their lines until replaced. Drawings stay unless a way is to replace them. */
export function withRecalculation(
  s: RoutePlannerState,
  dropLines = false,
  replaceOriginals = false,
): RoutePlannerState {
  const kept = drawnKeys(s)
  for (const key of replacedDrawings(s)) kept.delete(key)
  const next: RoutePlannerState = {
    ...s,
    // Keep original GPX lines visible while their replacement is calculated so a failure leaves them recoverable.
    segments: dropLines ? s.segments.filter(segment => isDrawn(segment) || isGpxOriginal(segment)) : s.segments,
    // The way details of the old lines no longer apply.
    routeStats: null,
    statsCache: {},
  }
  return withSettledRouter(
    withPendingLegs(
      next,
      legKeys(s.waypoints).filter(key => !kept.has(key)),
      false,
      replaceOriginals,
    ),
  )
}

/** Whether switching to `routingEngine` will recalculate existing legs. */
export function wouldRecalculateEngine(
  s: RoutePlannerState,
  routingEngine: RoutePlannerState['routingEngine'],
): boolean {
  if (s.routingEngine === routingEngine) return false
  if (s.pathBans) return true
  const replaced = replacedDrawings(s)
  const isCurrent = !s.dirtyEngines[routingEngine] && openLegs(s).length === replaced.length
  return !(s.loadedRoute !== null && s.segments.length > 0 && isCurrent)
}

/** Another router. A saved route already has its lines: they are only calculated again for changed settings. */
export function withRoutingEngine(
  s: RoutePlannerState,
  routingEngine: RoutePlannerState['routingEngine'],
  replaceOriginals = false,
) {
  if (s.routingEngine === routingEngine) return s
  const next = { ...withPathBanChoice(s, false), routingEngine }
  const replaced = replacedDrawings(s)
  return !wouldRecalculateEngine(s, routingEngine)
    ? withPendingLegs(next, replaced)
    : withRecalculation(next, true, replaceOriginals)
}

/**
 * The pending legs with new tokens, since the settings have changed. States
 * that waited for the same answer still do: they get the same `renewed` token.
 */
export function withRenewedTokens(s: RoutePlannerState, renewed: Map<symbol, symbol>): RoutePlannerState {
  const pendingLegs = Object.fromEntries(
    Object.entries(s.pendingLegs).map(([key, leg]) => {
      const token = renewed.get(leg.token) ?? Symbol()
      renewed.set(leg.token, token)
      return [key, { ...leg, token }]
    }),
  )
  return { ...s, pendingLegs }
}

const isPending = (s: RoutePlannerState, key: string, token: symbol) => s.pendingLegs[key]?.token === token

/** The state with the calculated line of a leg, unless the leg no longer waits for this answer. */
export function withRoutedLeg(
  s: RoutePlannerState,
  token: symbol,
  segment: RouteSegment,
  stats: RouteStats | null,
  ignoredM?: number,
): RoutePlannerState {
  const key = segmentKey(segment)
  if (!isPending(s, key, token)) return s
  const next = withLeg(s, segment)

  const statsCache = without(s.statsCache, new Set([key]))
  if (stats) statsCache[key] = stats
  const routed: RoutePlannerState = {
    ...next,
    lineProfile: plannerProfile(s),
    pathBans: s.pathBans && { ...s.pathBans, [key]: ignoredM },
    substituteProfiles: { ...s.substituteProfiles, [s.routingEngine]: false },
    // In a saved state, the leg had failed and was tried again. The server does not have its line.
    savedRevision: null,
    statsCache,
    // Saved routes carry only aggregate enrichment. Keep it until the segment
    // cache covers the whole route, otherwise an edit hides the untouched legs.
    routeStats:
      completeStats(next.segments, statsCache) ??
      (s.routeStats && withReplacedLine(s.routeStats, s.segments, next.segments)),
  }
  return withMissingElevations(withSettledRouter(routed), [key])
}

/** The state with the loaded elevations of a leg, unless the leg no longer waits for this answer. */
export function withLoadedElevations(
  s: RoutePlannerState,
  key: string,
  token: symbol,
  requested: RouteSegment[],
  loaded: RouteSegment[],
): RoutePlannerState {
  if (!isPending(s, key, token)) return s
  // A failed calculation of the leg stays failed.
  const next = withReplacedSegments({ ...s, pendingLegs: without(s.pendingLegs, new Set([key])) }, requested, loaded)
  // A drawn line gets more points with its elevations.
  return s.routeStats ? { ...next, routeStats: withReplacedLine(s.routeStats, s.segments, next.segments) } : next
}

/** The state after a failed calculation, unless the leg no longer waits for this answer. */
export function withFailedLeg(
  s: RoutePlannerState,
  key: string,
  token: symbol,
  failure: Omit<LegFailure, 'engine'>,
): RoutePlannerState {
  if (!isPending(s, key, token)) return s
  const { lineStale, elevationsDue, replacesOriginal } = s.pendingLegs[key]
  const next = withoutLegWork(s, [key])
  const failed = {
    ...next,
    failedLegs: {
      ...next.failedLegs,
      [key]: { ...failure, engine: s.routingEngine, ...(replacesOriginal && { replacesOriginal: true }) },
    },
  }
  if (lineStale) return withoutLines(failed, new Set([key]))
  const hasLine = s.segments.some(segment => segmentKey(segment) === key)
  return elevationsDue && hasLine ? withPendingElevations(failed, [key]) : withMissingElevations(failed, [key])
}

/**
 * Why the route has gaps or an old line: its failed legs, else the error of
 * another calculation. Kept drawings come last, since the notice offers to draw
 * its first leg.
 */
export function calculationErrorOf(s: RoutePlannerState): RouteCalculationError | null {
  const drawn = drawnKeys(s)
  const failed = s.waypoints.slice(1).flatMap((to, i) => {
    const from = s.waypoints[i]
    const failure = s.failedLegs[legKey(from, to)]
    return failure && !failure.dismissed ? [{ from, to, failure }] : []
  })
  const [gaps, drawings] = [false, true].map(isKept =>
    failed.filter(({ from, to }) => drawn.has(legKey(from, to)) === isKept),
  )
  return legFailureError([...gaps, ...drawings]) ?? s.calculationError
}
