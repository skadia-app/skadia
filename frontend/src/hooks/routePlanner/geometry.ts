import type { RouteElevationPoint, RouteSegment, RouteSubSegment, RouteWaypoint } from '@/api/routes'
import { catmullRom, polylineDistanceM } from '@/lib/catmull-rom'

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
    if (typeof dist_m === 'number' && (ele_m === null || typeof ele_m === 'number')) {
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

/** Rebuild geometry for an offroad segment from its control points. */
export function rebuildOffroadGeometry(seg: RouteSegment): RouteSegment {
  const cps = seg.control_points ?? []
  const lineCoords = seg.smooth ? catmullRom(cps) : [...cps]
  // Convert to GeoJSON [lng, lat] for geometry
  const geoCoords = lineCoords.map(([lat, lng]) => [lng, lat] as [number, number])
  return {
    ...seg,
    geometry: geoCoords.length >= 2 ? { type: 'LineString', coordinates: geoCoords } : undefined,
    distance_m: polylineDistanceM(lineCoords),
    elevation_estimated: true,
  }
}

export function segmentTotals(segments: RouteSegment[]): {
  distance_m: number
  elevation_gain: number
  elevation_loss: number
} {
  return {
    // Include approaches when the router reports them.
    distance_m: segments.reduce((acc, seg) => acc + (seg.total_distance_m ?? seg.distance_m), 0),
    elevation_gain: segments.reduce((acc, seg) => acc + seg.elevation_gain, 0),
    elevation_loss: segments.reduce((acc, seg) => acc + seg.elevation_loss, 0),
  }
}

// Concurrent requests may finish out of order. Keep unknown waypoints at the end.
export function segmentsInWaypointOrder(segments: RouteSegment[], waypoints: RouteWaypoint[]): RouteSegment[] {
  const wpOrder = new Map(waypoints.map((wp, i) => [wp.id, i]))
  return [...segments].sort(
    (a, b) => (wpOrder.get(a.from_waypoint) ?? Infinity) - (wpOrder.get(b.from_waypoint) ?? Infinity),
  )
}

/** Appends the line of a leg. Its first point repeats the end of the line so far. */
export function appendCoordinates(target: number[][], segment: RouteSegment) {
  const coords = segment.geometry?.coordinates ?? []
  for (let i = target.length === 0 ? 0 : 1; i < coords.length; i++) target.push(coords[i])
}

// Saving and elevation sampling both keep the repeated vertices at segment junctions.
export function combinedCoordinates(orderedSegments: RouteSegment[]): GeoJSON.Position[] {
  return orderedSegments.flatMap(seg => seg.geometry?.coordinates ?? [])
}

export function profileFromOrderedSegments(orderedSegments: RouteSegment[]): RouteElevationPoint[] | null {
  const out: RouteElevationPoint[] = []
  let offset = 0
  for (const seg of orderedSegments) {
    const profile = seg.elevation_profile
    if (!profile?.length) {
      // Preserve the distance gap when this segment has no elevation samples.
      offset += seg.distance_m ?? 0
      continue
    }
    // The first sample of every subsequent profile repeats the junction.
    for (let i = out.length > 0 ? 1 : 0; i < profile.length; i++) {
      out.push({ dist_m: offset + profile[i].dist_m, ele_m: profile[i].ele_m })
    }
    // Distances are local to the profile and can differ from the segment total.
    offset += profile[profile.length - 1].dist_m
  }
  return out.length > 0 ? out : null
}

export function buildCombinedProfileFromSegments(
  segments: RouteSegment[],
  waypoints: RouteWaypoint[],
): RouteElevationPoint[] | null {
  return profileFromOrderedSegments(segmentsInWaypointOrder(segments, waypoints))
}

/** Haversine distance in meters between two [lon, lat] points. */
function haversineDistanceM(a: GeoJSON.Position, b: GeoJSON.Position): number {
  const R = 6371000
  const dLat = ((b[1] - a[1]) * Math.PI) / 180
  const dLon = ((b[0] - a[0]) * Math.PI) / 180
  const sinDLat = Math.sin(dLat / 2)
  const sinDLon = Math.sin(dLon / 2)
  const h = sinDLat * sinDLat + Math.cos((a[1] * Math.PI) / 180) * Math.cos((b[1] * Math.PI) / 180) * sinDLon * sinDLon
  return 2 * R * Math.asin(Math.sqrt(h))
}

/** Subdivide long edges for elevation sampling, preserving all original vertices. */
export function densifyLineString(line: GeoJSON.LineString, stepM: number): GeoJSON.LineString {
  const coords = line.coordinates
  if (coords.length < 2 || stepM <= 0) return line

  const out: GeoJSON.Position[] = [coords[0]]
  for (let i = 1; i < coords.length; i++) {
    const a = coords[i - 1]
    const b = coords[i]
    const segM = haversineDistanceM(a, b)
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
