import type { RouteElevationPoint, RouteSegment, RouteSubSegment, RouteWaypoint } from '@/api/routes'
import { catmullRom, polylineDistanceM } from '@/lib/catmull-rom'
import { haversineM } from '@/lib/geoUtils'
import { joinProfiles, placeSegments, routeLengthM } from './routeAxis'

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

export const isDrawn = (segment: RouteSegment) => segment.mode === 'offroad'

/**
 * Rebuild geometry for an offroad segment from its control points. Lengths and
 * approaches of an earlier routed line are dropped. The elevation samples are
 * stretched to the new length until the new line has been sampled.
 */
export function rebuildOffroadGeometry(seg: RouteSegment): RouteSegment {
  const cps = seg.control_points ?? []
  const lineCoords = seg.smooth ? catmullRom(cps) : [...cps]
  // Convert to GeoJSON [lng, lat] for geometry
  const geoCoords = lineCoords.map(([lat, lng]) => [lng, lat] as [number, number])
  const distanceM = polylineDistanceM(lineCoords)
  const profileEndM = seg.elevation_profile?.at(-1)?.dist_m
  const stretch = profileEndM ? distanceM / profileEndM : 1
  return {
    ...seg,
    geometry: geoCoords.length >= 2 ? { type: 'LineString', coordinates: geoCoords } : undefined,
    distance_m: distanceM,
    total_distance_m: undefined,
    approach_from: undefined,
    approach_to: undefined,
    elevation_profile: seg.elevation_profile?.map(p => ({ ...p, dist_m: p.dist_m * stretch })),
    elevation_estimated: true,
  }
}

/** Climb and descent over all known elevations. */
export function climbAndDescent(elevations: (number | null | undefined)[]): [number, number] {
  let up = 0
  let down = 0
  let last: number | undefined
  for (const elevation of elevations) {
    if (elevation == null || !Number.isFinite(elevation)) continue
    const diff = elevation - (last ?? elevation)
    if (diff > 0) up += diff
    else down -= diff
    last = elevation
  }
  return [up, down]
}

/** A drawn segment with the elevations of its line. No router provides its climb. */
export function withSampledElevations(segment: RouteSegment, profile: RouteElevationPoint[] | null): RouteSegment {
  const [gain, loss] = climbAndDescent(profile?.map(p => p.ele_m) ?? [])
  return { ...segment, elevation_profile: profile, elevation_gain: gain, elevation_loss: loss }
}

export function segmentTotals(segments: RouteSegment[]): {
  distance_m: number
  elevation_gain: number
  elevation_loss: number
} {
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

/** Subdivide long edges for elevation sampling, preserving all original vertices. */
export function densifyLineString(line: GeoJSON.LineString, stepM: number): GeoJSON.LineString {
  const coords = line.coordinates
  if (coords.length < 2 || stepM <= 0) return line

  const out: GeoJSON.Position[] = [coords[0]]
  for (let i = 1; i < coords.length; i++) {
    const a = coords[i - 1]
    const b = coords[i]
    const segM = haversineM(a[1], a[0], b[1], b[0])
    if (segM > stepM) {
      const subdivisions = Math.ceil(segM / stepM)
      for (let k = 1; k < subdivisions; k++) {
        const t = k / subdivisions
        out.push([a[0] + (b[0] - a[0]) * t, a[1] + (b[1] - a[1]) * t])
      }
    }
    out.push(b)
  }
  return { type: 'LineString', coordinates: out }
}
