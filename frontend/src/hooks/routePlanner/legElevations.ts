import {
  legacyToRouteProfile,
  type ElevationPoint,
  type PlannedRoute,
  type RouteElevationPoint,
  type RouteSegment,
} from '@/api/routes'
import { getElevationAtVerticesChunked } from '@/api/elevation-chunked'
import { i18n } from '@/i18n/i18n'
import { limits } from '@/lib/gpx/preview'
import {
  buildCombinedProfileFromSegments,
  densifyLineString,
  extractElevationProfile,
  gpxMeasurements,
  isDrawn,
  segmentTotals,
  segmentsInWaypointOrder,
  withSampledElevations,
} from './geometry'
import { usesGpxPath } from './gpxOriginal'
import { hasElevations, isGpxOriginal, routeLengthM, runsAlong, segmentCoordinates } from './routeAxis'
import type { RoutePlannerState } from './state'

const OFFROAD_DENSIFY_STEP_M = 25

export { isGpxOriginal } from './routeAxis'

/** Whether the planner should try to fill this segment's elevation profile. */
export function needsElevationFill(segment: RouteSegment): boolean {
  return !isGpxOriginal(segment) && !hasElevations(segment)
}

/**
 * A leg with the elevations of its line, or without any when the server has
 * none: those of an earlier line must not stay. The dense line of a drawn leg
 * stays with its samples, so positions in the chart match the map.
 */
export async function loadElevations(
  segment: RouteSegment,
  addToast: Parameters<typeof getElevationAtVerticesChunked>[1],
  signal: AbortSignal,
): Promise<RouteSegment> {
  if (isGpxOriginal(segment)) return segment
  const sample = async (line: GeoJSON.LineString) => {
    try {
      const profile = await getElevationAtVerticesChunked(line, addToast, signal)
      return profile?.length ? profile : null
    } catch {
      return null
    }
  }
  if (isDrawn(segment) && segment.geometry) {
    const geometry = densifyLineString(segment.geometry, OFFROAD_DENSIFY_STEP_M, limits.points)
    if (!geometry) {
      // Keep the drawing intact rather than sampling at a coarser resolution.
      if (!signal.aborted) addToast?.({ type: 'warning', title: i18n.t('routePlanner.profileChart.unavailable') })
      return withSampledElevations(segment, null)
    }
    return withSampledElevations({ ...segment, geometry }, await sample(geometry))
  }
  // Heights in the coordinates do not help: the router has already dropped them as unusable.
  const elevation_profile = await sample({ type: 'LineString', coordinates: segmentCoordinates(segment) })
  return { ...segment, elevation_profile }
}

/** The profile that came with a route, also in the old format with fractions, if it runs along its segments. */
export function savedRouteProfile({
  elevation_profile,
  segments,
}: Pick<PlannedRoute, 'elevation_profile' | 'segments'>): RouteElevationPoint[] | null {
  const lengthM = routeLengthM(segments)
  if (!elevation_profile?.length || lengthM <= 0) return null
  const current = extractElevationProfile(elevation_profile)
  const points =
    current ??
    extractElevationProfile(legacyToRouteProfile(elevation_profile as unknown as ElevationPoint[], lengthM)) ??
    []
  if (points.filter(p => p.ele_m !== null).length < 2 || (current && !runsAlong(current, segments))) return null
  // The server only accepts profiles that start at 0.
  return points[0].dist_m > 0 ? [{ dist_m: 0, ele_m: points[0].ele_m }, ...points] : points
}

/** The elevation profile that came with a route, and the lines it belongs to. */
export interface SavedProfile {
  points: RouteElevationPoint[]
  lines: RouteSegment['geometry'][]
}

const linesOf = (segments: RouteSegment[]) => segments.map(segment => segment.geometry)

export function savedProfileOf(route: PlannedRoute): SavedProfile | null {
  const points = savedRouteProfile(route)
  return points && { points, lines: linesOf(route.segments) }
}

type MeasurementState = Pick<RoutePlannerState, 'segments' | 'waypoints' | 'savedProfile' | 'gpxDraft' | 'loadedRoute'>

export function routeMeasurements(state: MeasurementState) {
  if (usesGpxPath(state)) return gpxMeasurements(segmentsInWaypointOrder(state.segments, state.waypoints))
  return { elevationProfile: routeElevationProfile(state), totals: segmentTotals(state.segments) }
}

/**
 * The elevation profile of the route, as shown and saved. The legs provide it.
 * While some of them have no elevations, the profile that came with the route
 * is better, but only as long as no line has changed.
 */
export function routeElevationProfile({
  segments,
  waypoints,
  savedProfile,
}: Pick<RoutePlannerState, 'segments' | 'waypoints' | 'savedProfile'>): RouteElevationPoint[] | null {
  if (
    savedProfile &&
    !segments.some(isGpxOriginal) &&
    segments.some(segment => segment.geometry && needsElevationFill(segment))
  ) {
    const lines = linesOf(segmentsInWaypointOrder(segments, waypoints))
    const unchanged = lines.length === savedProfile.lines.length && lines.every((l, i) => l === savedProfile.lines[i])
    if (unchanged) return savedProfile.points
  }
  return buildCombinedProfileFromSegments(segments, waypoints)
}
