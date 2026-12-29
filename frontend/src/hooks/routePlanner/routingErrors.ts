import type { RouteWaypoint } from '@/api/routes'

/**
 * Why a routing request returned no route. Both routing endpoints answer a
 * failure with HTTP 200 and a top-level `status` instead of a
 * FeatureCollection: `no_route` (no way between the points), `no_data` (a
 * point lies where the server has no routing data), `brouter_unavailable`
 * (routing service not reachable), `timeout`, `error`. Unknown values and
 * answers without a usable line count as `error`. `unavailable` comes from the
 * planner itself: the server has no such router, so it was not asked.
 */
export type RoutingFailureStatus = 'no_route' | 'no_data' | 'brouter_unavailable' | 'timeout' | 'error' | 'unavailable'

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

/** A failed calculation of a leg, with the router that was asked. */
export type LegFailure = RoutingFailure & {
  engine: RoutingEngine
  /** The notice was closed. The leg still has no line for the current settings. */
  dismissed?: boolean
  /** True only when the user explicitly confirmed replacing an original GPX leg. */
  replacesOriginal?: boolean
}

/**
 * Why the last route calculation failed, as shown in the planner panel.
 * - `routing`: a routing request failed. `engine` is the router that was
 *   asked. `source` is `segment` for a segment between two waypoints,
 *   `saved_route` when a loaded route's line could not be recomputed (the
 *   saved line stays; always with the built-in router). `segments` lists
 *   every segment that failed for the same reason; `fromWaypointId` /
 *   `toWaypointId` name the first one. For `no_data`, `noDataWaypointIds`
 *   names the affected waypoints and `noDataPoints` holds every affected
 *   request point as [lat, lng], over all `segments`.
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
  | { kind: 'message'; message: string }

type RoutingCalculationError = Extract<RouteCalculationError, { kind: 'routing' }>

/** The routing error of `segments` (at least one). */
function routingErrorOf(
  status: RoutingFailureStatus,
  engine: RoutingEngine,
  source: 'segment' | 'saved_route',
  segments: FailedRouteSegment[],
): RoutingCalculationError {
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
    fromWaypointId: segments[0].fromWaypointId,
    toWaypointId: segments[0].toWaypointId,
    noDataWaypointIds: [...new Set(segments.flatMap(seg => seg.noDataWaypointIds))],
    noDataPoints,
    segments,
  }
}

/**
 * Request endpoints correspond to waypoints. Interior points sampled
 * from a saved line have coordinates only.
 */
function failedSegment(
  { pointIndices }: RoutingFailure,
  from: RouteWaypoint,
  to: RouteWaypoint,
  points: [number, number][],
): FailedRouteSegment {
  const indices = pointIndices.filter(i => i < points.length)
  const ids = indices.flatMap(i => (i === 0 ? [from.id] : i === points.length - 1 ? [to.id] : []))
  return {
    fromWaypointId: from.id,
    toWaypointId: to.id,
    noDataWaypointIds: [...new Set(ids)],
    noDataPoints: indices.map(i => points[i]),
  }
}

/** The error of a saved line that was requested through `points` and could not be recomputed. */
export function savedLineError(
  failure: RoutingFailure,
  from: RouteWaypoint,
  to: RouteWaypoint,
  points: [number, number][],
): RouteCalculationError {
  return routingErrorOf(failure.status, 'badrouter', 'saved_route', [failedSegment(failure, from, to, points)])
}

/** The error of failed legs: the reason of the first one, with all legs it applies to. */
export function legFailureError(
  failed: { from: RouteWaypoint; to: RouteWaypoint; failure: LegFailure }[],
): RouteCalculationError | null {
  if (failed.length === 0) return null
  const { status, engine } = failed[0].failure
  const segments = failed
    .filter(({ failure }) => failure.status === status)
    .map(({ from, to, failure }) => failedSegment(failure, from, to, [from.latlng, to.latlng]))
  return routingErrorOf(status, engine, 'segment', segments)
}
