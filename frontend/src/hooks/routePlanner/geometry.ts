import type { RouteElevationPoint, RouteSegment, RouteSubSegment, RouteWaypoint } from '@/api/routes'
import { catmullRom, lngNear, normalizeLng, polylineDistanceM } from '@/lib/catmull-rom'
import { haversineM } from '@/lib/geoUtils'
import { isGpxOriginal, joinProfiles, placeSegments, routeLengthM } from './routeAxis'

export function assignWaypointTypes(waypoints: RouteWaypoint[]): RouteWaypoint[] {
  if (waypoints.length === 0) return waypoints
  return waypoints.map((w, i) => ({
    ...w,
    type: i === 0 ? 'start' : i === waypoints.length - 1 ? 'end' : 'via',
  }))
}

/** Both ends of a leg, or null unless the two waypoints directly follow each other. */
export function legEnds(
  waypoints: RouteWaypoint[],
  fromId: string,
  toId: string,
): [RouteWaypoint, RouteWaypoint] | null {
  const idx = waypoints.findIndex(w => w.id === fromId)
  const to = waypoints[idx + 1]
  return idx >= 0 && to?.id === toId ? [waypoints[idx], to] : null
}

// A null elevation is a coverage gap. Keep it so the chart can show the gap.
export function extractElevationProfile(raw: unknown): RouteElevationPoint[] | undefined {
  if (!Array.isArray(raw)) return undefined
  const profile: RouteElevationPoint[] = []
  for (const point of raw) {
    if (point == null || typeof point !== 'object') continue
    const { dist_m, ele_m } = point as Record<string, unknown>
    if (typeof dist_m === 'number' && Number.isFinite(dist_m) && (ele_m === null || typeof ele_m === 'number')) {
      profile.push({ dist_m, ele_m })
    }
  }
  return profile.length > 0 ? profile : undefined
}

export function buildSegmentFromFeature(
  from: RouteWaypoint,
  to: RouteWaypoint,
  feature: GeoJSON.Feature | undefined,
): RouteSegment {
  const props = feature?.properties ?? {}
  const isFallback = props.fallback === true
  // The routing engines use different names for distance and elevation totals.
  const distance = Number(props['distance_m'] ?? props['track-length']) || 0
  const totalDistanceM = props['total_distance_m'] != null ? Number(props['total_distance_m']) : undefined
  const gain = Number(props['ascent_m'] ?? props['filtered ascend']) || 0
  const loss = Number(props['descent_m'] ?? props['filtered descend']) || 0

  const geometry = feature?.geometry as GeoJSON.LineString | undefined
  const approachFrom = props['approach_from'] as number[][] | undefined
  const approachTo = props['approach_to'] as number[][] | undefined
  const subSegments = (props['segments'] as RouteSubSegment[] | undefined) ?? []

  return {
    from_waypoint: from.id,
    to_waypoint: to.id,
    mode: isFallback ? 'offroad' : 'routed',
    geometry,
    control_points: isFallback ? [from.latlng, to.latlng] : [],
    smooth: true,
    distance_m: distance,
    total_distance_m: totalDistanceM,
    elevation_gain: gain,
    elevation_loss: loss,
    approach_from: approachFrom,
    approach_to: approachTo,
    sub_segments: subSegments,
    elevation_profile: extractElevationProfile(props.elevation_profile),
  }
}

export type ControlPoint = RouteWaypoint['latlng']

export const isDrawn = (segment: RouteSegment) => segment.mode === 'offroad'

const samePlace = (a: ControlPoint, b: ControlPoint) => haversineM(...a, ...b) < 1

/**
 * Control points that start and end at the waypoints of their leg. Everything
 * else relies on that. Older drawings may end beside a waypoint, then they keep
 * that point, or may have lost their ends.
 */
function betweenWaypoints([from, to]: [RouteWaypoint, RouteWaypoint], points: ControlPoint[]): ControlPoint[] {
  const starts = points.length > 0 && samePlace(points[0], from.latlng)
  const ends = points.length > (starts ? 1 : 0) && samePlace(points.at(-1)!, to.latlng)
  return starts && ends ? points : [...(starts ? [] : [from.latlng]), ...points, ...(ends ? [] : [to.latlng])]
}

/** Loaded segments. The control points of drawn ones start and end at their waypoints. */
export function withControlPointsAtEnds(segments: RouteSegment[], waypoints: RouteWaypoint[]): RouteSegment[] {
  const completed = segments.map(segment => {
    const ends = isDrawn(segment) && legEnds(waypoints, segment.from_waypoint, segment.to_waypoint)
    if (!ends) return segment
    const points = segment.control_points ?? []
    const complete = betweenWaypoints(ends, points)
    return complete === points ? segment : { ...segment, control_points: complete }
  })
  return completed.every((segment, i) => segment === segments[i]) ? segments : completed
}

/**
 * A leg drawn through control points, or straight without any between its
 * waypoints. Of an earlier drawing only its elevations stay, stretched to the new
 * length until the new line has been sampled.
 */
export function drawnSegment(
  ends: [RouteWaypoint, RouteWaypoint],
  points: ControlPoint[],
  drawing: Partial<RouteSegment> = {},
): RouteSegment {
  const [from, to] = ends
  const controlPoints = betweenWaypoints(ends, points)
  const { smooth = true, elevation_profile, elevation_gain = 0, elevation_loss = 0 } = drawing
  const line = smooth ? catmullRom(controlPoints) : controlPoints
  const distanceM = polylineDistanceM(line)
  const profileEndM = elevation_profile?.at(-1)?.dist_m
  const stretch = profileEndM ? distanceM / profileEndM : 1
  return {
    from_waypoint: from.id,
    to_waypoint: to.id,
    mode: 'offroad',
    geometry: { type: 'LineString', coordinates: line.map(([lat, lng]) => [lng, lat]) },
    control_points: controlPoints,
    smooth,
    distance_m: distanceM,
    elevation_gain,
    elevation_loss,
    elevation_estimated: true,
    elevation_profile: elevation_profile?.map(p => ({ ...p, dist_m: p.dist_m * stretch })),
    sub_segments: [],
  }
}

type Elevation = number | null | undefined

/** Each range is inclusive. A lone value has a position but no slope. */
export function* elevationBlocks(values: readonly Elevation[]) {
  let start = 0
  for (let i = 0; i < values.length; i++) {
    if (Number.isFinite(values[i])) continue
    if (start < i) yield { start, end: i - 1 }
    start = i + 1
  }
  if (start < values.length) yield { start, end: values.length - 1 }
}

/** Missing samples separate climbs. A level pair is distinct from no pair. */
export function elevationTotals(values: readonly Elevation[]) {
  let gain = 0,
    loss = 0,
    pairs = 0
  for (const { start, end } of elevationBlocks(values)) {
    pairs += end - start
    for (let i = start + 1; i <= end; i++) {
      const diff = values[i]! - values[i - 1]!
      if (diff > 0) gain += diff
      else loss -= diff
    }
  }
  return pairs ? { gain, loss, partial: pairs !== values.length - 1 } : null
}

export function climbAndDescent(elevations: readonly Elevation[]): [number, number] {
  const totals = elevationTotals(elevations)
  return [totals?.gain ?? 0, totals?.loss ?? 0]
}

/** A drawn segment with the elevations of its line. No router provides its climb. */
export function withSampledElevations(segment: RouteSegment, profile: RouteElevationPoint[] | null): RouteSegment {
  const [gain, loss] = climbAndDescent(profile?.map(p => p.ele_m) ?? [])
  return { ...segment, elevation_profile: profile, elevation_gain: gain, elevation_loss: loss }
}

/** Only profile-aware views can label and show partial climbs. */
function gpxProfileTotals(profile: RouteElevationPoint[]) {
  const profileElevation = elevationTotals(profile.map(p => p.ele_m))
  return {
    distance_m: profile.at(-1)?.dist_m ?? 0,
    elevation_gain: profileElevation && !profileElevation.partial ? profileElevation.gain : 0,
    elevation_loss: profileElevation && !profileElevation.partial ? profileElevation.loss : 0,
    profileElevation,
  }
}

/** The GPX axis includes approaches and explicit gaps even after a full replacement. */
export function gpxMeasurements(ordered: RouteSegment[]) {
  const elevationProfile = joinProfiles(placeSegments(ordered, true)) ?? []
  return { elevationProfile, totals: gpxProfileTotals(elevationProfile) }
}

export function segmentTotals(
  segments: RouteSegment[],
  joined?: RouteElevationPoint[] | null,
): {
  distance_m: number
  elevation_gain: number
  elevation_loss: number
  profileElevation?: ReturnType<typeof elevationTotals>
} {
  if (segments.some(isGpxOriginal)) return gpxProfileTotals(joined ?? joinProfiles(placeSegments(segments)) ?? [])
  return {
    distance_m: routeLengthM(segments),
    elevation_gain: segments.reduce((acc, seg) => acc + seg.elevation_gain, 0),
    elevation_loss: segments.reduce((acc, seg) => acc + seg.elevation_loss, 0),
  }
}

// Concurrent requests may finish out of order. Keep unknown waypoints at the end.
export function segmentsInWaypointOrder(segments: RouteSegment[], waypoints: RouteWaypoint[]): RouteSegment[] {
  const wpOrder = new Map(waypoints.map((wp, i) => [wp.id, i]))
  const position = (segment: RouteSegment) => wpOrder.get(segment.from_waypoint) ?? waypoints.length
  // A repeated ID does not tell which of its places a segment starts from.
  if (wpOrder.size < waypoints.length) return segments
  if (segments.every((segment, i) => i === 0 || position(segments[i - 1]) <= position(segment))) return segments
  return [...segments].sort((a, b) => position(a) - position(b))
}

/** Appends the next line of a route. Its first point repeats the end of the line so far. */
export function appendCoordinates(target: GeoJSON.Position[], line: GeoJSON.Position[] = []) {
  for (let i = target.length === 0 ? 0 : 1; i < line.length; i++) target.push(line[i])
}

// Saving and elevation sampling both keep the repeated vertices at segment junctions.
export function combinedCoordinates(orderedSegments: RouteSegment[]): GeoJSON.Position[] {
  return orderedSegments.flatMap(seg => seg.geometry?.coordinates ?? [])
}

export function buildCombinedProfileFromSegments(
  segments: RouteSegment[],
  waypoints: RouteWaypoint[],
): RouteElevationPoint[] | null {
  return joinProfiles(placeSegments(segmentsInWaypointOrder(segments, waypoints)))
}

/** Preserve every vertex. When a budget is given, reject the whole expansion before allocating samples. */
export function densifyLineString(line: GeoJSON.LineString, stepM: number): GeoJSON.LineString
export function densifyLineString(line: GeoJSON.LineString, stepM: number, maxPoints: number): GeoJSON.LineString | null
export function densifyLineString(
  line: GeoJSON.LineString,
  stepM: number,
  maxPoints?: number,
): GeoJSON.LineString | null {
  const coords = line.coordinates
  const limit = maxPoints ?? Number.MAX_SAFE_INTEGER
  if (coords.length > limit) return null
  if (coords.length < 2 || stepM <= 0) return line

  const steps: number[] = []
  let count = coords.length
  for (let i = 1; i < coords.length; i++) {
    const a = coords[i - 1]
    const b = coords[i]
    const segM = haversineM(a[1], a[0], b[1], b[0])
    const subdivisions = Math.max(1, Math.ceil(segM / stepM))
    count += subdivisions - 1
    // Legacy waypoint placement has no sampling budget and expects a line even for invalid old data.
    if (!Number.isSafeInteger(count)) return maxPoints === undefined ? line : null
    if (count > limit) return null
    steps.push(subdivisions)
  }

  const out: GeoJSON.Position[] = [coords[0]]
  for (const [i, subdivisions] of steps.entries()) {
    const a = coords[i]
    const b = coords[i + 1]
    const delta = lngNear(b[0], a[0]) - a[0]
    for (let k = 1; k < subdivisions; k++) {
      const t = k / subdivisions
      out.push([normalizeLng(a[0] + delta * t), a[1] + (b[1] - a[1]) * t])
    }
    out.push(b)
  }
  return { type: 'LineString', coordinates: out }
}
