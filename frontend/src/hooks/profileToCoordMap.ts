/**
 * ProfileToCoordMap — side-channel mapping from combined-profile index to
 * combined-coordinate index. Prerequisite for Appendix-B hover sync
 * (plan Phase D.1.4 / Phase E hover brush).
 *
 * Profile and distances come from the shared route axis (routeAxis.ts).
 */
import type { RouteSegment, RouteWaypoint, RouteElevationPoint } from '@/api/routes'
import { cumulativeDistancesM } from '@/lib/geoUtils'
import { appendCoordinates, segmentsInWaypointOrder } from './routePlanner/geometry'
import { joinProfiles, placeSamples, placeSegments, segmentCoordinates } from './routePlanner/routeAxis'

/** Index i → coordIdx: the combined-coordinate index corresponding to
 *  combined-profile point i. Length equals the combined profile length. */
export type ProfileToCoordMap = number[]

function nearestDistanceIndex(cumulative: number[], target: number): number {
  if (cumulative.length === 0) return -1
  if (target <= cumulative[0]) return 0
  const lastIdx = cumulative.length - 1
  if (target >= cumulative[lastIdx]) return lastIdx

  let lo = 0
  let hi = lastIdx
  while (lo < hi) {
    const mid = Math.floor((lo + hi) / 2)
    if (cumulative[mid] < target) {
      lo = mid + 1
    } else {
      hi = mid
    }
  }

  const nextIdx = lo
  const prevIdx = lo - 1
  return Math.abs(target - cumulative[prevIdx]) <= Math.abs(cumulative[nextIdx] - target) ? prevIdx : nextIdx
}

/**
 * Builds the joined profile, the coordinates it runs over including the
 * approaches, and the coordinate index of every profile point.
 *
 * Returns null when no segment carries an elevation_profile (same contract
 * as buildCombinedProfileFromSegments — null means "no profile data yet").
 */
export function buildProfileToCoordMap(
  segments: RouteSegment[],
  waypoints: RouteWaypoint[],
): {
  profile: RouteElevationPoint[]
  map: ProfileToCoordMap
  coords: [number, number][]
} | null {
  const placed = placeSegments(segmentsInWaypointOrder(segments, waypoints))
  const profile = joinProfiles(placed)
  if (!profile) return null

  const map: ProfileToCoordMap = []
  const coords: [number, number][] = []
  const samples = placeSamples(placed)
  for (const place of placed) {
    const { segment, lengthM, coversApproaches } = place
    const segCoords = segmentCoordinates(segment) as [number, number][]
    const cumulative = cumulativeDistancesM(segCoords)
    // A profile without the approaches runs only over the line between them.
    const lineStartIdx = Math.max(0, (segment.approach_from?.length ?? 0) - 1)
    const lineEndIdx = lineStartIdx + (segment.geometry?.coordinates.length ?? 0) - 1
    const fromM = coversApproaches ? 0 : (cumulative[lineStartIdx] ?? 0)
    const toM = (coversApproaches ? cumulative.at(-1) : cumulative[lineEndIdx]) ?? fromM

    const firstIdx = Math.max(0, coords.length - 1)
    appendCoordinates(coords, segCoords)

    // Line and profile differ in their number of points and slightly in length.
    const scale = lengthM > 0 ? (toM - fromM) / lengthM : 0
    while (samples[map.length]?.placed === place) {
      const distM = fromM + samples[map.length].offsetM * scale
      map.push(firstIdx + Math.max(0, nearestDistanceIndex(cumulative, distM)))
    }
  }
  return { profile, map, coords }
}

/**
 * Fallback mapping for routes where the chart profile exists only as a combined
 * route profile while individual segments do not yet carry per-segment profiles.
 * This keeps hover and brush zoom usable for legacy DB rows and DEM-fallback
 * profiles. The mapping is distance-ratio based, so it tolerates profile and
 * geometry arrays with different sample counts.
 */
export function buildFallbackProfileToCoordMap(
  profile: RouteElevationPoint[] | null,
  coords: [number, number][],
): {
  profile: RouteElevationPoint[]
  map: ProfileToCoordMap
  coords: [number, number][]
} | null {
  if (!profile || profile.length === 0 || coords.length < 2) return null

  const cumulative = cumulativeDistancesM(coords)
  const totalCoordDist = cumulative[cumulative.length - 1]
  const profileStart = profile[0]?.dist_m ?? 0
  const profileEnd = profile[profile.length - 1]?.dist_m ?? profileStart
  const totalProfileDist = profileEnd - profileStart
  if (totalCoordDist <= 0 || totalProfileDist <= 0) return null

  const map = profile.map(pt => {
    const ratio = Math.max(0, Math.min(1, (pt.dist_m - profileStart) / totalProfileDist))
    return nearestDistanceIndex(cumulative, ratio * totalCoordDist)
  })

  return { profile, map, coords }
}

export function profileIdxAtDist(distM: number, profile: RouteElevationPoint[]): number {
  if (profile.length === 0) return -1
  if (distM <= profile[0].dist_m) return 0
  const lastIdx = profile.length - 1
  if (distM >= profile[lastIdx].dist_m) return lastIdx

  let lo = 0
  let hi = lastIdx
  while (lo < hi) {
    const mid = Math.floor((lo + hi) / 2)
    if (profile[mid].dist_m < distM) {
      lo = mid + 1
    } else {
      hi = mid
    }
  }

  const nextIdx = lo
  const prevIdx = lo - 1
  const prevDelta = Math.abs(distM - profile[prevIdx].dist_m)
  const nextDelta = Math.abs(profile[nextIdx].dist_m - distM)
  return prevDelta <= nextDelta ? prevIdx : nextIdx
}

export function hoverPointAtFraction(
  fraction: number,
  totalDistanceM: number,
  profile: RouteElevationPoint[],
  profileToCoordMap: ProfileToCoordMap,
  coords: [number, number][],
): { lat: number; lng: number } | null {
  if (totalDistanceM <= 0 || profile.length === 0) return null
  const profileIdx = profileIdxAtDist(fraction * totalDistanceM, profile)
  if (profileIdx < 0) return null
  const coordIdx = profileToCoordMap[profileIdx]
  const coord = coords[coordIdx]
  if (!coord) return null
  const [lng, lat] = coord
  return { lat, lng }
}

export function bboxForProfileDistRange(
  startDistM: number,
  endDistM: number,
  profile: RouteElevationPoint[],
  profileToCoordMap: ProfileToCoordMap,
  coords: [number, number][],
): [number, number, number, number] | null {
  if (profile.length === 0 || coords.length === 0) return null
  const startProfileIdx = profileIdxAtDist(Math.min(startDistM, endDistM), profile)
  const endProfileIdx = profileIdxAtDist(Math.max(startDistM, endDistM), profile)
  if (startProfileIdx < 0 || endProfileIdx < 0) return null

  const startCoordIdx = profileToCoordMap[startProfileIdx]
  const endCoordIdx = profileToCoordMap[endProfileIdx]
  if (startCoordIdx == null || endCoordIdx == null) return null
  // Both dist endpoints snapped to the same coord → degenerate single-point bbox.
  // A single [lon,lat,lon,lat] bbox would cause fitBounds to zoom to maxZoom=15
  // on a single point. Return null so the caller skips the fitBounds call.
  if (startCoordIdx === endCoordIdx) return null

  const from = Math.max(0, Math.min(startCoordIdx, endCoordIdx))
  const to = Math.min(coords.length - 1, Math.max(startCoordIdx, endCoordIdx))
  let minLng = Infinity
  let minLat = Infinity
  let maxLng = -Infinity
  let maxLat = -Infinity

  for (let idx = from; idx <= to; idx++) {
    const coord = coords[idx]
    if (!coord) continue
    const [lng, lat] = coord
    minLng = Math.min(minLng, lng)
    minLat = Math.min(minLat, lat)
    maxLng = Math.max(maxLng, lng)
    maxLat = Math.max(maxLat, lat)
  }

  if (!Number.isFinite(minLng) || !Number.isFinite(minLat) || !Number.isFinite(maxLng) || !Number.isFinite(maxLat)) {
    return null
  }
  return [minLng, minLat, maxLng, maxLat]
}
