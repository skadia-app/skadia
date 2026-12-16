import type { RouteWaypoint } from '@/api/routes'

/**
 * Why a routing request returned no route. Both routing endpoints answer a
 * failure with HTTP 200 and a top-level `status` instead of a
 * FeatureCollection: `no_route` (no way between the points), `no_data` (a
 * point lies where the server has no routing data), `brouter_unavailable`
 * (routing service not reachable), `timeout`, `error`. Unknown values and
 * answers without a usable line count as `error`.
 */
export type RoutingFailureStatus = 'no_route' | 'no_data' | 'brouter_unavailable' | 'timeout' | 'error'

const ROUTING_FAILURE_STATUSES: readonly RoutingFailureStatus[] = [
  'no_route',
  'no_data',
  'brouter_unavailable',
  'timeout',
  'error',
]

/** Outcome of a routing request that produced no route. */
export interface RoutingFailure {
  status: RoutingFailureStatus
  /**
   * `no_data` only: indices of the request points without routing data, in
   * request order (from = 0, vias from 1, to = last index).
   */
  pointIndices: number[]
}

function failureStatus(raw: unknown): RoutingFailureStatus {
  return ROUTING_FAILURE_STATUSES.includes(raw as RoutingFailureStatus) ? (raw as RoutingFailureStatus) : 'error'
}

/**
 * Reads a routing response: null when it carries a route (first feature with
 * a line of at least two points), otherwise why it failed. The `error` text of
 * a failure is diagnostic only and is not read.
 */
export function routingFailureOf(result: unknown): RoutingFailure | null {
  const body = (result ?? {}) as { status?: unknown; waypoints?: unknown; features?: unknown }
  if (typeof body.status === 'string') {
    const status = failureStatus(body.status)
    const pointIndices =
      status === 'no_data' && Array.isArray(body.waypoints)
        ? body.waypoints.filter((i): i is number => Number.isInteger(i) && i >= 0)
        : []
    return { status, pointIndices }
  }
  const feature = Array.isArray(body.features) ? (body.features[0] as GeoJSON.Feature | undefined) : undefined
  // Older answers carried the status on the first feature.
  const featureStatus = feature?.properties?.status
  if (typeof featureStatus === 'string') return { status: failureStatus(featureStatus), pointIndices: [] }
  const geometry = feature?.geometry
  if (geometry?.type !== 'LineString' || geometry.coordinates.length < 2) {
    return { status: 'error', pointIndices: [] }
  }
  return null
}

/** Router of the planner: the built-in one (BadRouter) or BRouter. */
export type RoutingEngine = 'badrouter' | 'brouter'

/**
 * A segment (or the saved line, from the first to the last waypoint) whose
 * routing request failed, with the affected waypoints and request points.
 */
export interface FailedRouteSegment {
  fromWaypointId: string
  toWaypointId: string
  noDataWaypointIds: string[]
  noDataPoints: [number, number][]
}

/**
 * Why the last route calculation failed, as shown in the planner panel.
 * - `routing`: a routing request failed. `engine` is the router that was
 *   asked. `source` is `segment` for a segment between two waypoints,
 *   `saved_route` when a loaded route's line could not be recomputed (the
 *   saved line stays; always with the built-in router). `segments` lists
 *   every failed segment of the calculation (several when one calculation
 *   found no data in several places); `fromWaypointId` / `toWaypointId` name
 *   the latest one. For `no_data`, `noDataWaypointIds` names the affected
 *   waypoints and `noDataPoints` holds every affected request point as
 *   [lat, lng], over all `segments`.
 * - `unavailable`: the router is not available (already announced by a toast).
 * - `message`: any other failure, with a translated message.
 */
export type RouteCalculationError =
  | {
      kind: 'routing'
      status: RoutingFailureStatus
      engine: RoutingEngine
      source: 'segment' | 'saved_route'
      fromWaypointId: string
      toWaypointId: string
      noDataWaypointIds: string[]
      noDataPoints: [number, number][]
      segments: FailedRouteSegment[]
    }
  | { kind: 'unavailable' }
  | { kind: 'message'; message: string }

type RoutingCalculationError = Extract<RouteCalculationError, { kind: 'routing' }>

/** The routing error of `segments` (at least one); the latest one names the error's own segment. */
function routingErrorOf(
  status: RoutingFailureStatus,
  engine: RoutingEngine,
  source: 'segment' | 'saved_route',
  segments: FailedRouteSegment[],
): RoutingCalculationError {
  const latest = segments[segments.length - 1]
  const seen = new Set<string>()
  const noDataPoints = segments
    .flatMap(seg => seg.noDataPoints)
    .filter(([lat, lng]) => {
      const key = `${lat},${lng}`
      if (seen.has(key)) return false
      seen.add(key)
      return true
    })
  return {
    kind: 'routing',
    status,
    engine,
    source,
    fromWaypointId: latest.fromWaypointId,
    toWaypointId: latest.toWaypointId,
    noDataWaypointIds: [...new Set(segments.flatMap(seg => seg.noDataWaypointIds))],
    noDataPoints,
    segments,
  }
}

/**
 * Request endpoints correspond to waypoints. Interior points sampled
 * from a saved line have coordinates only.
 */
export function routingCalculationError(
  failure: RoutingFailure,
  engine: RoutingEngine,
  source: 'segment' | 'saved_route',
  from: RouteWaypoint,
  to: RouteWaypoint,
  points: [number, number][],
): RoutingCalculationError {
  const indices = failure.pointIndices.filter(i => i < points.length)
  const ids = indices.flatMap(i => (i === 0 ? [from.id] : i === points.length - 1 ? [to.id] : []))
  return routingErrorOf(failure.status, engine, source, [
    {
      fromWaypointId: from.id,
      toWaypointId: to.id,
      noDataWaypointIds: [...new Set(ids)],
      noDataPoints: indices.map(i => points[i]),
    },
  ])
}

/** Keep every missing-data location from one calculation, replacing retries of the same leg. */
export function withFailedSegment(
  previous: RouteCalculationError | null,
  next: RoutingCalculationError,
): RoutingCalculationError {
  if (
    previous?.kind !== 'routing' ||
    previous.source !== 'segment' ||
    next.source !== 'segment' ||
    previous.status !== 'no_data' ||
    next.status !== 'no_data' ||
    previous.engine !== next.engine
  ) {
    return next
  }
  const latest = next.segments[next.segments.length - 1]
  const earlier = previous.segments.filter(
    seg => !(seg.fromWaypointId === latest.fromWaypointId && seg.toWaypointId === latest.toWaypointId),
  )
  return routingErrorOf(next.status, next.engine, next.source, [...earlier, ...next.segments])
}

/**
 * The error without the failed segments that match `drop` (a segment that
 * was computed again, or no longer exists): null when none is left, the
 * error itself when none matches or it is no routing error.
 */
export function errorWithoutSegments(
  err: RouteCalculationError | null,
  drop: (seg: FailedRouteSegment) => boolean,
): RouteCalculationError | null {
  if (err?.kind !== 'routing') return err
  const kept = err.segments.filter(seg => !drop(seg))
  if (kept.length === err.segments.length) return err
  return kept.length === 0 ? null : routingErrorOf(err.status, err.engine, err.source, kept)
}

/** Matches the failed segment between `fromId` and `toId`. */
export const isSegment = (fromId: string, toId: string) => (seg: FailedRouteSegment) =>
  seg.fromWaypointId === fromId && seg.toWaypointId === toId

/** Matches the failed segments that involve waypoint `wpId`. */
export const involvesWaypoint = (wpId: string) => (seg: FailedRouteSegment) =>
  seg.fromWaypointId === wpId || seg.toWaypointId === wpId
