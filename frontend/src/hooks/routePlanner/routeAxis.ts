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
}

/** Length of a segment on the route axis: its own profile, else the best known total. */
export function segmentLengthM(segment: RouteSegment): number {
  const lengths = [segment.elevation_profile?.at(-1)?.dist_m, segment.total_distance_m]
  return (
    lengths.find(m => m != null && Number.isFinite(m) && m > 0 && !endsEarly(m, segment)) ?? segment.distance_m ?? 0
  )
}

/**
 * Without elevations for the last ways, profile and total end well before the
 * line. A recorded distance can be longer than the drawn line, so a length that
 * reaches the end of the line is complete too.
 */
function endsEarly(lengthM: number, { distance_m, geometry }: RouteSegment): boolean {
  const isShorterThan = (lineM: number) => lengthM < Math.max(lineM / 2, lineM * 0.98 - 50)
  return isShorterThan(distance_m ?? 0) && (!geometry || isShorterThan(lineLengthM(geometry.coordinates)))
}

function lineLengthM(line: GeoJSON.Position[] | undefined): number {
  return line?.length ? cumulativeDistancesM(line).at(-1)! : 0
}

export function routeLengthM(segments: RouteSegment[]): number {
  return segments.reduce((sum, segment) => sum + segmentLengthM(segment), 0)
}

/** How much of a segment's length its approaches take up. */
export function approachLengthsM(segment: RouteSegment): { beforeM: number; afterM: number; covered: boolean } {
  const beforeM = lineLengthM(segment.approach_from)
  const afterM = lineLengthM(segment.approach_to)
  if (beforeM + afterM === 0) return { beforeM: 0, afterM: 0, covered: false }
  // Elevations added to older routes follow only the routed line.
  const covered = segmentLengthM(segment) >= lineLengthM(segment.geometry?.coordinates) + (beforeM + afterM) / 2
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

/** Places segments in travel order one after another on the route axis. */
export function placeSegments(ordered: RouteSegment[]): PlacedSegment[] {
  let startM = 0
  return ordered.map(segment => {
    const lengthM = segmentLengthM(segment)
    const { beforeM, afterM, covered } = approachLengthsM(segment)
    const placed = {
      segment,
      startM,
      lengthM,
      lineStartM: startM + beforeM,
      lineLengthM: lengthM - beforeM - afterM,
      coversApproaches: covered,
    }
    startM += lengthM
    return placed
  })
}

/** Joins the segment profiles. A segment without one leaves a gap of its length. */
export function joinProfiles(placed: PlacedSegment[]): RouteElevationPoint[] | null {
  const out: RouteElevationPoint[] = []
  for (const { segment, startM } of placed) {
    const profile = segment.elevation_profile ?? []
    // The first sample of every subsequent profile repeats the junction.
    for (let i = out.length > 0 ? 1 : 0; i < profile.length; i++) {
      out.push({ dist_m: startM + profile[i].dist_m, ele_m: profile[i].ele_m })
    }
  }
  return out.length > 0 ? out : null
}
