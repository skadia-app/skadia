import { lngNear } from '@/lib/catmull-rom'
import { MAX_LATITUDE } from '@/lib/mapLayerArea'
import { arc, samePoint } from './geometry'
import type { Leg, Point } from './types'

type Coordinates = [number, number]
type Kind = 'line' | 'approach' | 'pending' | 'gap' | 'preview' | 'range'

/** Keep each edge in the same world as its predecessor. Dense network paths retain every vertex. */
function coordinates(path: Point[], densify = true) {
  const result: Coordinates[] = []
  function add(p: Point) {
    const previous = result.at(-1)
    result.push([previous ? lngNear(p.lng, previous[0]) : p.lng, p.lat])
  }
  for (let i = 0; i < path.length; i++) {
    const a = path[i - 1]
    const b = path[i]
    // Short network edges need no interpolation. Skip the distance calculation and allocation for them.
    if (densify && a && Math.abs(a.lat - b.lat) + Math.abs(a.lng - b.lng) > 0.04) {
      const curve = arc(a, b)
      for (let j = 1; j < curve.length - 1; j++) add(curve[j])
    }
    add(b)
  }
  return result
}

function polygon(ring: Point[]) {
  const path = coordinates(samePoint(ring[0], ring.at(-1)!) ? ring : [...ring, ring[0]])
  const first = path[0]
  const last = path.at(-1)!
  // A perimeter winding once around a pole ends one world away. Connect along
  // the map edge on the smaller side instead of drawing a chord across the map.
  if (Math.abs(last[0] - first[0]) > 180) {
    let north = 0
    for (let i = 1; i < path.length; i++) {
      const [x, y] = path[i]
      const [prevX, prevY] = path[i - 1]
      north += (x - prevX) * Math.sin(((y + prevY) * Math.PI) / 360)
    }
    const edge = north * (last[0] - first[0]) > 0 ? MAX_LATITUDE : -MAX_LATITUDE
    path.push([last[0], edge], [first[0], edge], first)
  }
  return path
}

export function marker({ lng, lat }: Point, index = 0): GeoJSON.Feature<GeoJSON.Point> {
  return { type: 'Feature', properties: { index }, geometry: { type: 'Point', coordinates: [lng, lat] } }
}

export function line(path: Point[], kind: Kind, index = 0): GeoJSON.Feature<GeoJSON.LineString> {
  return {
    type: 'Feature',
    properties: { kind, index },
    geometry: { type: 'LineString', coordinates: coordinates(path, kind !== 'preview') },
  }
}

function legFeatures({ path, approaches, error, pending }: Leg, index: number) {
  if (error || pending) return [line(path, error ? 'gap' : 'pending', index)]
  // Approaches are already included in the measured path. Cut at the
  // shared ends so their dashed strokes have no solid line underneath.
  let start = 0
  let end = path.length
  for (const approach of approaches) {
    if (samePoint(approach[0], path[0])) start = approach.length - 1
    else end = path.length - approach.length + 1
  }
  const features = approaches.map(approach => line(approach, 'approach', index))
  if (end - start > 1) features.push(line(start || end < path.length ? path.slice(start, end) : path, 'line', index))
  return features
}

export function confirmedFeatures(points: Point[], legs: Leg[], ring: Point[] | null): GeoJSON.Feature[] {
  const features: GeoJSON.Feature[] = [...points.map(marker), ...legs.flatMap(legFeatures)]
  if (ring && ring.length >= 3) {
    features.push({ type: 'Feature', properties: {}, geometry: { type: 'Polygon', coordinates: [polygon(ring)] } })
  }
  return features
}
