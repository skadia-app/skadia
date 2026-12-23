import {
  legacyToRouteProfile,
  type ElevationPoint,
  type PlannedRoute,
  type RouteElevationPoint,
  type RouteSegment,
} from '@/api/routes'
import { getElevationAtVerticesChunked } from '@/api/elevation-chunked'
import { densifyLineString, extractElevationProfile, withSampledElevations } from './geometry'
import { routeLengthM, runsAlong, segmentCoordinates } from './routeAxis'

const OFFROAD_DENSIFY_STEP_M = 25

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
  const sample = async (line: GeoJSON.LineString) => {
    try {
      const profile = await getElevationAtVerticesChunked(line, addToast, signal)
      return profile?.length ? profile : null
    } catch {
      return null
    }
  }
  if (segment.mode === 'offroad' && segment.geometry) {
    const geometry = densifyLineString(segment.geometry, OFFROAD_DENSIFY_STEP_M)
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
