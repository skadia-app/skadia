import type { RouteElevationPoint, RouteSegment } from '@/api/routes'
import { cumulativeDistancesM } from '@/lib/geoUtils'

/**
 * The distance axis of a route, shared by totals, elevation profile, chart and
 * map position. It runs over the approaches as well as the routed line.
 *
 * `distance_m` is not a length on this axis: it leaves out the approaches. Use
 * it only for values that refer to the routed line itself.
 *
 * The GPX export follows the same rules (`segmentProfileRange`).
 */
export interface PlacedSegment {
  segment: RouteSegment
  /** Start of the segment, including its first approach. */
  startM: number
  lengthM: number
  /** Start of `segment.geometry`, after the first approach if the axis includes it. */
  lineStartM: number
  /** Length of `segment.geometry` on the axis. */
  lineLengthM: number
  coversApproaches: boolean
  /** Keep missing file heights and include the full leg, even after replacing all originals. */
  gpx: boolean
}

/** The file owns both the line and every elevation gap, even in an all-null profile. */
export const isGpxOriginal = (segment: RouteSegment) => segment.gpx_original === true

/** Old routes have segments without one. */
export const hasLine = ({ geometry }: RouteSegment) => Boolean(geometry?.coordinates.length)

/** Whether a segment has elevations. Points without a value, or without a distance as in old routes, are none. */
export function hasElevations({ elevation_profile }: RouteSegment): boolean {
  return elevation_profile?.some(p => Number.isFinite(p?.dist_m) && Number.isFinite(p?.ele_m)) ?? false
}

/** Length of a segment on the route axis: its own profile, else the best known total. */
export function segmentLengthM(segment: RouteSegment): number {
  const lengths = [segment.elevation_profile?.at(-1)?.dist_m, segment.total_distance_m]
  return (
    lengths.find(m => m != null && Number.isFinite(m) && m > 0 && !endsEarly(m, [segment])) ?? segment.distance_m ?? 0
  )
}

/**
 * Without elevations for the last ways, profile and total end well before the
 * line. A recorded distance can be longer than the drawn line, so a length that
 * reaches the end of the line is complete too.
 */
function endsEarly(lengthM: number, segments: RouteSegment[]): boolean {
  const isShorterThan = (lineM: number) => lengthM < Math.max(lineM / 2, lineM * 0.98 - 50)
  return (
    isShorterThan(sumOf(segments, segment => segment.distance_m ?? 0)) &&
    (segments.some(segment => !segment.geometry) ||
      isShorterThan(sumOf(segments, segment => lineLengthM(segment.geometry?.coordinates))))
  )
}

/** Whether a profile runs along these segments, from their start to their end. */
export function runsAlong(profile: RouteElevationPoint[], segments: RouteSegment[]): boolean {
  const endM = profile.at(-1)?.dist_m ?? 0
  // Profiles can cover approaches that the lengths of old segments leave out.
  const lengthM = Math.max(
    routeLengthM(segments),
    sumOf(segments, segment => lineLengthM(segmentCoordinates(segment))),
  )
  return (
    endM > 0 &&
    endM <= lengthM * 1.02 + 50 &&
    !endsEarly(endM, segments) &&
    profile.every((p, i) => i === 0 || p.dist_m >= profile[i - 1].dist_m)
  )
}

const sumOf = (segments: RouteSegment[], lengthM: (segment: RouteSegment) => number) =>
  segments.reduce((sum, segment) => sum + lengthM(segment), 0)

function lineLengthM(line: GeoJSON.Position[] | undefined): number {
  return line?.length ? cumulativeDistancesM(line).at(-1)! : 0
}

export function routeLengthM(segments: RouteSegment[]): number {
  return sumOf(segments, segments.some(isGpxOriginal) ? gpxLengthM : segmentLengthM)
}

/** How much of a segment's length its approaches take up. */
function approachLengthsM(
  segment: RouteSegment,
  lengthM: number,
  gpx: boolean,
): { beforeM: number; afterM: number; covered: boolean } {
  const beforeM = lineLengthM(segment.approach_from)
  const afterM = lineLengthM(segment.approach_to)
  if (beforeM + afterM === 0) return { beforeM: 0, afterM: 0, covered: false }
  // Elevations added to older routes follow only the routed line.
  const lineM = lineLengthM(segment.geometry?.coordinates)
  if (gpx) {
    // Scale the entire leg when the supplied profile differs slightly from the measured line.
    const scale = lengthM / (beforeM + lineM + afterM)
    return { beforeM: beforeM * scale, afterM: afterM * scale, covered: true }
  }
  const covered = lengthM >= lineM + (beforeM + afterM) / 2
  return covered ? { beforeM, afterM, covered } : { beforeM: 0, afterM: 0, covered }
}

/** The line of a segment with its approaches, which share their inner end with it. */
export function segmentCoordinates(segment: RouteSegment): GeoJSON.Position[] {
  return [
    ...(segment.approach_from ?? []).slice(0, -1),
    ...(segment.geometry?.coordinates ?? []),
    ...(segment.approach_to ?? []).slice(1),
  ]
}

/** A missing profile spans the whole drawn leg, including both approaches. */
function gpxLengthM(segment: RouteSegment): number {
  return segment.elevation_profile?.at(-1)?.dist_m ?? lineLengthM(segmentCoordinates(segment))
}

/** Places segments in travel order one after another on the route axis. */
export function placeSegments(ordered: RouteSegment[], gpx = ordered.some(isGpxOriginal)): PlacedSegment[] {
  let startM = 0
  return ordered.map(segment => {
    const lengthM = gpx ? gpxLengthM(segment) : segmentLengthM(segment)
    const { beforeM, afterM, covered } = approachLengthsM(segment, lengthM, gpx)
    const placed = {
      segment,
      startM,
      lengthM,
      lineStartM: startM + beforeM,
      lineLengthM: lengthM - beforeM - afterM,
      coversApproaches: covered,
      gpx,
    }
    startM += lengthM
    return placed
  })
}

/** Distance on the route axis of every vertex of `segment.geometry`. */
export function vertexDistancesM({ segment, lineStartM, lineLengthM }: PlacedSegment): number[] {
  return distancesOnAxis(segment.geometry?.coordinates ?? [], lineStartM, lineLengthM)
}

/** The supplied axis and the drawn line may differ slightly in length. */
export function distancesOnAxis(line: GeoJSON.Position[], startM: number, lengthM: number) {
  const cumulative = cumulativeDistancesM(line)
  const scale = lengthM / (cumulative.at(-1) || 1)
  return cumulative.map(distM => startM + distM * scale)
}

/** Where a distance lies in an ascending list: `t` of the way from `index` to the next entry. */
export function locateDistance(distancesM: number[], distM: number): { index: number; t: number } {
  let lo = 0
  let hi = distancesM.length - 1
  while (lo < hi) {
    const mid = (lo + hi) >> 1
    if (distancesM[mid] < distM) lo = mid + 1
    else hi = mid
  }
  // `lo` is the first entry at or after the distance, or the last one.
  if (lo === 0 || distancesM[lo] <= distM) return { index: lo, t: 0 }
  return { index: lo - 1, t: (distM - distancesM[lo - 1]) / (distancesM[lo] - distancesM[lo - 1]) }
}

/** A point of the joined profile, with its segment and the distance from the start of that segment. */
interface PlacedSample {
  placed: PlacedSegment
  offsetM: number
  ele_m: number | null
}

function segmentProfile({ segment, lengthM, gpx }: PlacedSegment): RouteElevationPoint[] {
  const profile = gpx || hasElevations(segment) ? (segment.elevation_profile ?? []) : []
  if (!gpx || profile.length) return profile
  // The midpoint keeps a gap even if both adjoining files supply the endpoints.
  return [0, lengthM / 2, lengthM].map(dist_m => ({ dist_m, ele_m: null }))
}

function appendSamples(
  samples: PlacedSample[],
  placed: PlacedSegment,
  profile: RouteElevationPoint[],
  atBoundary: boolean,
) {
  const previous = atBoundary ? samples.at(-1) : undefined
  if (previous && isGpxOriginal(placed.segment) && profile.length) {
    // Even a missing file height wins over a calculated one. Between files keep the first known height.
    if (!isGpxOriginal(previous.placed.segment) || previous.ele_m === null) previous.ele_m = profile[0].ele_m
  }
  for (const { dist_m, ele_m } of previous ? profile.slice(1) : profile) {
    samples.push({ placed, offsetM: dist_m, ele_m })
  }
}

/**
 * Samples of the joined profile, from the start to the end of the route. Where
 * a segment has no elevations, or none for its last part, a sample without a
 * value keeps the elevations on both sides apart.
 */
function placeSamples(route: PlacedSegment[]): PlacedSample[] {
  const samples: PlacedSample[] = []
  let endM = 0
  const withLength = route.filter(({ lengthM }) => lengthM > 0)
  for (const [i, placed] of withLength.entries()) {
    const { startM, lengthM } = placed
    const profile = segmentProfile(placed)
    appendSamples(samples, placed, profile, endM >= startM)
    const knownM = profile.at(-1)?.dist_m ?? 0
    endM = startM + knownM
    if (knownM >= lengthM) continue
    const missing = [...(samples.length === 0 ? [0] : []), (knownM + lengthM) / 2]
    if (i === withLength.length - 1) missing.push(lengthM)
    for (const offsetM of missing) samples.push({ placed, offsetM, ele_m: null })
  }
  return samples
}

/** Joins the segment profiles. GPX routes keep every sample even without a single known height. */
export function joinProfiles(route: PlacedSegment[]): RouteElevationPoint[] | null {
  if (!route.some(({ segment, gpx }) => gpx || hasElevations(segment))) return null
  return placeSamples(route).map(({ placed, offsetM, ele_m }) => ({ dist_m: placed.startM + offsetM, ele_m }))
}
