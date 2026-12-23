import { legacyToRouteProfile, type ElevationPoint, type PlannedRoute, type RouteElevationPoint } from '@/api/routes'
import { extractElevationProfile } from './geometry'
import { routeLengthM, runsAlong } from './routeAxis'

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
