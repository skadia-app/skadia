import type { MapArea } from '@/lib/mapLayerArea'
import type { Map as MapLibreMap, PaddingOptions } from '@/lib/maplibre'
import { TILE_SIZE } from '@/lib/tileTemplate'
import { latToWorldY, lngToWorldX, worldXToLng, worldYToLat } from '@/lib/webMercator'

export type XY = { x: number; y: number }
export type Position = [lng: number, lat: number]
export const rad = Math.PI / 180

const latitudeLimit = worldYToLat(0, 0)

// One world is one unit. Keep x continuous through the antimeridian.
export const ground = ([lng, lat]: Position): XY => ({
  x: lngToWorldX(lng, 0) / TILE_SIZE,
  y: Math.abs(lat) === latitudeLimit ? (lat > 0 ? 0 : 1) : latToWorldY(lat, 0) / TILE_SIZE,
})
export const position = ({ x, y }: XY): Position => [worldXToLng(x * TILE_SIZE, 0), worldYToLat(y * TILE_SIZE, 0)]

export interface View {
  width: number
  height: number
  origin: XY
  focus: XY
  scale: number
  bearing: number
  roll: number
  cosPitch: number
  perspective: number
}

// The bounds calculation is planar. Retaining a tilted camera can clip
// the near corners even when padding covers the whole results panel.
export function fitSearchBounds(map: MapLibreMap, bounds: MapArea, padding: number | PaddingOptions, maxZoom?: number) {
  map.fitBounds(bounds, { padding, pitch: 0, roll: 0, ...(maxZoom == null ? {} : { maxZoom }) })
}

// Snapshot the flat map with public camera parameters. In particular, unprojecting
// a screen corner alone cannot tell whether its ray hit the ground behind the eye.
export function drawingView(map: MapLibreMap): View {
  const { clientWidth: width, clientHeight: height } = map.getContainer()
  const center = map.getCenter()
  const { x, y } = map.project(center)
  const pitch = map.getPitch() * rad
  const focalLength = height / (2 * Math.tan((map.getVerticalFieldOfView() * rad) / 2))
  return {
    width,
    height,
    origin: ground([center.lng, center.lat]),
    focus: { x, y },
    scale: 512 * 2 ** map.getZoom(),
    bearing: map.getBearing() * rad,
    roll: map.getRoll() * rad,
    cosPitch: Math.cos(pitch),
    perspective: Math.sin(pitch) / focalLength,
  }
}

function rotate(x: number, y: number, angle: number) {
  const c = Math.cos(angle),
    s = Math.sin(angle)
  return { x: x * c - y * s, y: x * s + y * c }
}

type Ray = XY & { w: number }

function ray(view: View, pixel: XY): Ray {
  const { focus, roll, bearing, scale, cosPitch, perspective, origin } = view
  const p = rotate(pixel.x - focus.x, pixel.y - focus.y, roll)
  const w = cosPitch + p.y * perspective
  const delta = rotate(p.x * cosPitch, p.y, bearing)
  return { x: origin.x * w + delta.x / scale, y: origin.y * w + delta.y / scale, w }
}

export function divided({ x, y, w }: Ray): XY | null {
  if (!(w > 1e-12) || !Number.isFinite(x / w) || !Number.isFinite(y / w)) return null
  return { x: x / w, y: y / w }
}

export function unproject(view: View, pixel: XY) {
  return divided(ray(view, pixel))
}

export function screenRay(view: View, point: XY): Ray {
  const { origin, focus, scale, bearing, roll, cosPitch, perspective } = view
  const p = rotate((point.x - origin.x) * scale, (point.y - origin.y) * scale, -bearing)
  const w = 1 - p.y * perspective
  const delta = rotate(p.x, p.y * cosPitch, -roll)
  return { x: focus.x * w + delta.x, y: focus.y * w + delta.y, w }
}

export function project(view: View, point: XY) {
  return divided(screenRay(view, point))
}

export function corners(a: XY, b: XY) {
  return [a, { x: b.x, y: a.y }, b, { x: a.x, y: b.y }]
}

export function between(a: Ray, b: Ray, t: number): Ray {
  return { x: a.x + (b.x - a.x) * t, y: a.y + (b.y - a.y) * t, w: a.w + (b.w - a.w) * t }
}

function clip(points: Ray[], distance: (p: Ray) => number) {
  const result: Ray[] = []
  let prev = points.at(-1)!
  for (const point of points) {
    const a = distance(prev),
      b = distance(point)
    if (a * b < 0) result.push(between(prev, point, a / (a - b)))
    if (b >= 0) result.push(point)
    prev = point
  }
  return result
}

// In homogeneous coordinates the two latitude bounds are linear half-planes,
// even where a viewport crosses the horizon. A remaining w=0 means an unbounded
// strip of world copies. Rectangles must have four finite corners before clipping.
export function footprint(view: View, bounds?: [XY, XY]): Position[] | null {
  if (!(view.width > 0 && view.height > 0)) return null
  const [a, b] = bounds ?? [
    { x: 0, y: 0 },
    { x: view.width, y: view.height },
  ]
  if (Math.abs(a.x - b.x) < 1e-5 || Math.abs(a.y - b.y) < 1e-5) return null
  const rays = corners(a, b).map(p => ray(view, p))
  if (bounds && rays.some(p => !divided(p))) return null
  const polygon = clip(
    clip(rays, p => p.y),
    p => p.w - p.y,
  )
  const points: XY[] = []
  for (const p of polygon) {
    const q = divided(p)
    if (!q) return null
    q.y = Math.min(1, Math.max(0, q.y))
    if (!points.some(other => Math.hypot(q.x - other.x, q.y - other.y) < 1e-14)) points.push(q)
  }
  if (points.length < 3) return null
  // A degenerate screen box or a tangency to the world edge has no interior.
  const [p, q, r] = points
  if (!((q.x - p.x) * (r.y - p.y) - (q.y - p.y) * (r.x - p.x))) return null
  return points.map(position)
}
