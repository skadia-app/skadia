import type { RouteElevationPoint, RouteSegment, RouteSubSegment, RouteWaypoint } from '@/api/routes'
import { cumulativeDistancesM } from '@/lib/geoUtils'
import { gpxPosition, samePlace } from '@/lib/gpx/lines'
import { originalLeg } from './gpxOriginal'
import { appendCoordinates, climbAndDescent, extractElevationProfile } from './geometry'
import {
  hasElevations,
  isGpxOriginal,
  joinProfiles,
  locateDistance,
  placeSegments,
  routeLengthM,
  vertexDistancesM,
} from './routeAxis'

/** Vertices of a line where its interior waypoints split it into legs. */
interface Placement {
  waypoints: RouteWaypoint[]
  cuts: number[]
}

// How much farther from the line, summed over all waypoints, their stored order
// may place them before the order along the line replaces it.
const ORDER_TOLERANCE_M = 100
// Weight of a changed position along the line against the distance from it.
const PROGRESS_WEIGHT = 0.05

/** Distances in metres on a local plane; only used to find the closest vertex. */
function planarDistance(coords: GeoJSON.Position[]): (waypoint: RouteWaypoint, vertex: number) => number {
  const degreeM = 111195
  const lngScale = Math.cos((coords[0][1] * Math.PI) / 180)
  return ({ latlng: [lat, lng] }, vertex) =>
    Math.hypot(coords[vertex][1] - lat, (coords[vertex][0] - lng) * lngScale) * degreeM
}

/**
 * Picks one interior vertex per waypoint, strictly ascending and with the
 * lowest total cost. A closest-vertex search per waypoint would mix up the two
 * directions of an out-and-back route.
 */
function ascendingVertices(
  vertexCount: number,
  waypointCount: number,
  cost: (waypoint: number, vertex: number) => number,
) {
  let previous = new Float64Array(vertexCount)
  const taken = new Uint8Array(waypointCount * vertexCount)
  for (let w = 0; w < waypointCount; w++) {
    const best = new Float64Array(vertexCount).fill(Infinity)
    // Leave one vertex for each remaining waypoint and one for the end.
    for (let v = w + 1; v < vertexCount - (waypointCount - w); v++) {
      const total = previous[v - 1] + cost(w, v)
      if (total < best[v - 1]) {
        best[v] = total
        taken[w * vertexCount + v] = 1
      } else {
        best[v] = best[v - 1]
      }
    }
    previous = best
  }

  const vertices: number[] = []
  let v = vertexCount - 2
  const total = previous[v]
  for (let w = waypointCount - 1; w >= 0; w--) {
    while (!taken[w * vertexCount + v]) v--
    vertices.unshift(v--)
  }
  return { vertices, total }
}

/**
 * Places the interior waypoints of a route on its line. Imported waypoints are
 * usually listed in travel order; if that order does not fit the line, the
 * order along the line wins. Returns null when the line has too few vertices.
 */
export function placeOnLine(coords: GeoJSON.Position[], waypoints: RouteWaypoint[]): Placement | null {
  if (coords.length < waypoints.length + 2) return null
  const distance = planarDistance(coords)
  const place = (ordered: RouteWaypoint[]) =>
    ascendingVertices(coords.length, ordered.length, (w, v) => distance(ordered[w], v))

  const closest = new Map(
    waypoints.map(waypoint => {
      let vertex = 0
      for (let v = 1; v < coords.length; v++) if (distance(waypoint, v) < distance(waypoint, vertex)) vertex = v
      return [waypoint, vertex]
    }),
  )
  const sorted = [...waypoints].sort((a, b) => closest.get(a)! - closest.get(b)!)
  const asStored = place(waypoints)
  if (sorted.every((waypoint, i) => waypoint === waypoints[i])) return { waypoints, cuts: asStored.vertices }
  const alongLine = place(sorted)
  return alongLine.total + ORDER_TOLERANCE_M < asStored.total
    ? { waypoints: sorted, cuts: alongLine.vertices }
    : { waypoints, cuts: asStored.vertices }
}

/**
 * Finds the same waypoints on a recalculated line. `progress` holds their
 * positions on the previous line (0 to 1) and tells apart places the route
 * passes more than once.
 */
export function placeOnRecalculatedLine(
  coords: GeoJSON.Position[],
  waypoints: RouteWaypoint[],
  progress: number[],
): number[] | null {
  if (coords.length < waypoints.length + 2) return null
  const distance = planarDistance(coords)
  const cumulative = cumulativeDistancesM(coords)
  const length = cumulative[cumulative.length - 1]
  return ascendingVertices(
    coords.length,
    waypoints.length,
    (w, v) => distance(waypoints[w], v) + PROGRESS_WEIGHT * Math.abs(cumulative[v] - progress[w] * length),
  ).vertices
}

/** Splits `total` in proportion to `weights`, or to `fallback` when they carry no information. */
function apportion(total: number, weights: number[], fallback: number[]): number[] {
  const sum = weights.reduce((acc, w) => acc + w, 0)
  return sum > 0 ? weights.map(w => (total * w) / sum) : fallback.map(share => total * share)
}

// Sub-segment distances start at the network line, without the approach.
function clipSubSegments(subs: RouteSubSegment[], from: number, to: number, fromM: number, toM: number) {
  return subs
    .filter(sub => sub.from_idx < to && sub.to_idx > from)
    .map(sub => ({
      ...sub,
      from_idx: Math.max(sub.from_idx, from) - from,
      to_idx: Math.min(sub.to_idx, to) - from,
      ...(sub.from_dist_m != null && { from_dist_m: Math.max(sub.from_dist_m, fromM) - fromM }),
      ...(sub.to_dist_m != null && { to_dist_m: Math.min(sub.to_dist_m, toM) - fromM }),
    }))
}

/** Where a profile is cut: the sample there, and its own samples next to it. */
interface ProfileCut {
  sample: RouteElevationPoint
  beforeIdx: number
  afterIdx: number
}

/** Cuts a profile at distances, at a sample of its own where it has one, else between two of them. */
function cutProfile(profile: RouteElevationPoint[], cutsM: number[]): ProfileCut[] {
  const distancesM = profile.map(p => p.dist_m)
  const atSample = (index: number) => ({ sample: profile[index], beforeIdx: index - 1, afterIdx: index + 1 })
  const last = profile.length - 1
  return cutsM.map((distM, i) => {
    // The profile can end with several samples at the same distance.
    if (i === cutsM.length - 1 && distancesM[last] - distM < 1) return atSample(last)
    const { index, t } = locateDistance(distancesM, distM)
    const [before, after] = [profile[index], profile[index + 1]]
    if (!after || distM - before.dist_m < 1) return atSample(index)
    if (after.dist_m - distM < 1) return atSample(index + 1)
    const known = before.ele_m !== null && after.ele_m !== null
    const ele_m = known ? before.ele_m! + (after.ele_m! - before.ele_m!) * t : null
    return { sample: { dist_m: distM, ele_m }, beforeIdx: index, afterIdx: index + 1 }
  })
}

/** The profile between two cuts, counted from the first. */
function profileBetween(profile: RouteElevationPoint[], from: ProfileCut, to: ProfileCut): RouteElevationPoint[] {
  const samples =
    from.sample === to.sample
      ? [from.sample]
      : [from.sample, ...profile.slice(from.afterIdx, to.beforeIdx + 1), to.sample]
  return samples.map(p => ({ dist_m: p.dist_m - from.sample.dist_m, ele_m: p.ele_m }))
}

/**
 * Splits a segment into one leg per pair of neighbouring waypoints. The joined
 * legs have the same line, profile and totals as the segment.
 */
export function splitAtWaypoints(segment: RouteSegment, waypoints: RouteWaypoint[], cuts: number[]): RouteSegment[] {
  const coords = segment.geometry?.coordinates ?? []
  const bounds = [0, ...cuts, coords.length - 1]
  const profile = extractElevationProfile(segment.elevation_profile)

  // Original GPX legs split strictly by vertex index, even below 1 m, keeping every sample and gap.
  if (
    isGpxOriginal(segment) &&
    profile &&
    profile.length === coords.length &&
    cuts.every((cut, i) => Number.isInteger(cut) && cut > (i === 0 ? 0 : cuts[i - 1]) && cut < coords.length - 1)
  ) {
    return waypoints.slice(1).map((_, i) => {
      const fromIdx = bounds[i]
      const toIdx = bounds[i + 1]
      const legCoords = coords.slice(fromIdx, toIdx + 1)
      const baseDist = profile[fromIdx].dist_m
      const legProfile = profile.slice(fromIdx, toIdx + 1).map((p, j) => ({
        dist_m: j === 0 ? 0 : p.dist_m - baseDist,
        ele_m: p.ele_m,
      }))
      return originalLeg(waypoints[i].id, waypoints[i + 1].id, legCoords, legProfile, segment.total_distance_m != null)
    })
  }

  const cumulative = cumulativeDistancesM(coords)
  const lineM = cumulative[cumulative.length - 1]
  const legCount = bounds.length - 1

  // Only the outer legs have approaches.
  const [placed] = placeSegments([segment])
  const { lengthM: axisEndM, lineStartM, lineLengthM } = placed
  const verticesM = vertexDistancesM(placed)
  const axisM = bounds.map((vertex, i) => {
    if (i === 0) return 0
    if (i === legCount) return axisEndM
    return lineM > 0 ? verticesM[vertex] : lineStartM + (i / legCount) * lineLengthM
  })
  const networkAxisM = bounds.map(vertex => (lineM > 0 ? (cumulative[vertex] / lineM) * segment.distance_m : 0))
  const profileCuts = profile && cutProfile(profile, axisM)

  const legs = waypoints.slice(1).map((_, i) => {
    const legProfile = profile && profileCuts && profileBetween(profile, profileCuts[i], profileCuts[i + 1])
    const geometry = coords.slice(bounds[i], bounds[i + 1] + 1)
    const elevations = legProfile ? legProfile.map(p => p.ele_m) : geometry.map(c => c[2])
    return {
      profile: legProfile ?? null,
      geometry,
      share: lineM > 0 ? (cumulative[bounds[i + 1]] - cumulative[bounds[i]]) / lineM : 1 / legCount,
      climb: climbAndDescent(elevations),
    }
  })
  const shares = legs.map(leg => leg.share)
  const climbs = legs.map(leg => leg.climb[0])
  const descents = legs.map(leg => leg.climb[1])
  const gains = apportion(segment.elevation_gain, climbs, shares)
  const losses = apportion(segment.elevation_loss, descents, shares)
  const axisLengthM = axisEndM || 1

  return legs.map((leg, i) => ({
    ...segment,
    from_waypoint: waypoints[i].id,
    to_waypoint: waypoints[i + 1].id,
    geometry: { type: 'LineString', coordinates: leg.geometry },
    distance_m: segment.distance_m * leg.share,
    total_distance_m: segment.total_distance_m && (segment.total_distance_m * (axisM[i + 1] - axisM[i])) / axisLengthM,
    elevation_gain: gains[i],
    elevation_loss: losses[i],
    approach_from: i === 0 ? segment.approach_from : undefined,
    approach_to: i === legCount - 1 ? segment.approach_to : undefined,
    sub_segments:
      segment.sub_segments &&
      clipSubSegments(segment.sub_segments, bounds[i], bounds[i + 1], networkAxisM[i], networkAxisM[i + 1]),
    elevation_profile: leg.profile,
  }))
}

function joinOriginalLegs(first: RouteSegment, second: RouteSegment): RouteSegment | null {
  if (first.approach_from?.length || second.approach_to?.length) return null
  const firstCoords = first.geometry!.coordinates
  const secondCoords = second.geometry!.coordinates
  const firstProfile = extractElevationProfile(first.elevation_profile)
  const secondProfile = extractElevationProfile(second.elevation_profile)
  if (!firstProfile || !secondProfile) return null
  if (firstProfile.length !== firstCoords.length || secondProfile.length !== secondCoords.length) return null
  const end = firstCoords.at(-1)!
  const start = secondCoords[0]
  const endPos = gpxPosition(end[0], end[1])
  const startPos = gpxPosition(start[0], start[1])
  if (typeof endPos === 'string' || typeof startPos === 'string' || !samePlace(endPos, startPos)) return null
  if (firstProfile.at(-1)!.ele_m !== secondProfile[0].ele_m) return null

  const coordinates: GeoJSON.Position[] = []
  appendCoordinates(coordinates, firstCoords)
  appendCoordinates(coordinates, secondCoords)
  const firstEndDist = firstProfile.at(-1)!.dist_m
  const joinedProfile: RouteElevationPoint[] = [
    ...firstProfile.map(p => ({ ...p })),
    ...secondProfile.slice(1).map(p => ({ dist_m: firstEndDist + p.dist_m, ele_m: p.ele_m })),
  ]
  return originalLeg(
    first.from_waypoint,
    second.to_waypoint,
    coordinates,
    joinedProfile,
    first.total_distance_m != null || second.total_distance_m != null,
  )
}

/**
 * Joins the legs before and after a waypoint into one with the same line. Returns
 * null unless both follow ways and meet at the same place: only then do line,
 * profile and distances simply add up.
 */
export function joinLegs(first: RouteSegment, second: RouteSegment): RouteSegment | null {
  const legs = [first, second]
  if (legs.some(leg => leg.mode !== 'routed' || (leg.geometry?.coordinates.length ?? 0) < 2)) return null
  if (first.approach_to?.length || second.approach_from?.length) return null

  const firstOriginal = isGpxOriginal(first)
  const secondOriginal = isGpxOriginal(second)
  // Never merge an original GPX leg with a calculated leg or mark a mixed leg as original.
  if (firstOriginal !== secondOriginal) return null

  if (firstOriginal) return joinOriginalLegs(first, second)

  // Legs that were routed separately can end at different places on the way.
  const [end, start] = [first.geometry!.coordinates.at(-1)!, second.geometry!.coordinates[0]]
  if (cumulativeDistancesM([end, start])[1] > 1) return null

  const coordinates: GeoJSON.Position[] = []
  for (const leg of legs) appendCoordinates(coordinates, leg.geometry?.coordinates)
  const junctionIdx = first.geometry!.coordinates.length - 1
  return {
    ...first,
    to_waypoint: second.to_waypoint,
    geometry: { type: 'LineString', coordinates },
    distance_m: first.distance_m + second.distance_m,
    total_distance_m: legs.some(leg => leg.total_distance_m != null) ? routeLengthM(legs) : undefined,
    elevation_gain: first.elevation_gain + second.elevation_gain,
    elevation_loss: first.elevation_loss + second.elevation_loss,
    approach_to: second.approach_to,
    sub_segments: [
      ...(first.sub_segments ?? []),
      ...(second.sub_segments ?? []).map(sub => ({
        ...sub,
        from_idx: sub.from_idx + junctionIdx,
        to_idx: sub.to_idx + junctionIdx,
        ...(sub.from_dist_m != null && { from_dist_m: sub.from_dist_m + first.distance_m }),
        ...(sub.to_dist_m != null && { to_dist_m: sub.to_dist_m + first.distance_m }),
      })),
    ],
    elevation_profile: legs.every(hasElevations) ? joinProfiles(placeSegments(legs)) : null,
  }
}
