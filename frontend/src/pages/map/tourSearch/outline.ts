import { drawingLine } from '@/lib/catmull-rom'
import { EARTH_RADIUS_M } from '@/lib/geoUtils'
import {
  between,
  corners,
  divided,
  footprint,
  ground,
  position,
  project,
  rad,
  screenRay,
  type Position,
  type View,
  type XY,
} from './projection'
import { circlePoint, handles, type CircleArea, type Selection } from './selection'

type Ray = ReturnType<typeof screenRay>
type Segment = [XY, XY]

// Clip before perspective division. An edge can be partly visible even when
// one of its endpoints is behind the camera.
function planes({ width, height }: View) {
  // Keep the full stroke of a freshly captured viewport at the canvas edge.
  return [
    (p: Ray) => p.x + 3 * p.w,
    (p: Ray) => p.y + 3 * p.w,
    (p: Ray) => (width + 3) * p.w - p.x,
    (p: Ray) => (height + 3) * p.w - p.y,
  ]
}

function edge(bounds: ReturnType<typeof planes>, a: Ray, b: Ray, segments: Segment[]) {
  for (const distance of bounds) {
    const start = distance(a),
      end = distance(b)
    if (start < 0 && end < 0) return
    if (start < 0) a = between(a, b, start / (start - end))
    else if (end < 0) b = between(a, b, start / (start - end))
  }
  const p = divided(a),
    q = divided(b)
  if (p && q) segments.push([p, q])
}

// Break each half at the longitude extremum and the latitude cutoffs. The
// resulting arcs are monotone in both coordinates, so the endpoint box bounds
// the whole arc and can cheaply reject even very large off-screen circles.
function breaks(area: CircleArea) {
  const lat = area.center[1] * rad,
    angle = area.radiusM / EARTH_RADIUS_M
  const stop = [0, Math.PI]
  const limit = Math.sin(position({ x: 0, y: 0 })[1] * rad)
  for (const cosine of [
    Math.tan(lat) * Math.tan(angle),
    ...[limit, -limit].map(z => (z - Math.sin(lat) * Math.cos(angle)) / (Math.cos(lat) * Math.sin(angle))),
  ])
    if (Math.abs(cosine) < 1) stop.push(Math.acos(cosine))
  return stop.sort((a, b) => a - b)
}

function circleOutline(view: View, area: CircleArea, bounds: ReturnType<typeof planes>, segments: Segment[]) {
  const stops = breaks(area)
  const sinRadius = Math.sin(area.radiusM / EARTH_RADIUS_M)
  const magnification = view.scale * (1 + Math.hypot(view.width, view.height) * view.perspective)
  const sample = (angle: number) => ground(circlePoint(area, angle))

  function refine(start: number, end: number, a: XY, b: XY) {
    const box = corners(a, b).map(p => screenRay(view, p))
    if (bounds.some(distance => box.every(p => distance(p) < 0))) return
    const depth = Math.min(...box.map(p => p.w))
    const maxLat = Math.max(Math.abs(position(a)[1]), Math.abs(position(b)[1])) * rad
    // On the unit sphere the speed and acceleration are both sin(radius).
    // Mercator stretches by sec(latitude); rotation of the local basis and
    // variation of scale each contribute at most one more speed squared.
    // The chord error is bounded by max acceleration * angular step² / 8.
    const speed = sinRadius / Math.cos(maxLat)
    const error = (speed * (1 + 2 * speed) * (end - start) ** 2) / (16 * Math.PI)
    const mid = (start + end) / 2
    if (error * magnification <= 0.75 * depth || mid === start || mid === end) {
      edge(bounds, box[0], box[2], segments)
      return
    }
    const p = sample(mid)
    refine(start, mid, a, p)
    refine(mid, end, p, b)
  }

  for (const sign of [1, -1]) {
    for (let i = 1; i < stops.length; i++) {
      const start = sign * stops[i - 1],
        end = sign * stops[i]
      const middle = sample((start + end) / 2)
      if (middle.y >= 0 && middle.y <= 1) refine(start, end, sample(start), sample(end))
    }
  }
}

export function visibleWorldSpan(view: View): [number, number] | null {
  const visible = footprint(view)?.map(p => ground(p).x)
  return visible ? [Math.min(...visible), Math.max(...visible)] : null
}

function copies(view: View, visible: [number, number] | null, west: number, east: number) {
  const nearest = Math.round(view.origin.x - (west + east) / 2)
  if (!visible) return [nearest]
  const first = Math.ceil(visible[0] - east),
    last = Math.floor(visible[1] - west)
  // At grazing angles an entire world can occupy less than one pixel.
  if (last - first > view.width + view.height) return [nearest]
  return Array.from({ length: Math.max(0, last - first + 1) }, (_, i) => first + i)
}

export function outline(view: View, selection: Selection) {
  const segments: Segment[] = []
  const bounds = planes(view)
  const visible = visibleWorldSpan(view)
  const { area } = selection
  if (area.kind === 'circle') {
    const { x } = ground(area.center)
    for (const offset of copies(view, visible, x - 0.5, x + 0.5)) {
      circleOutline({ ...view, origin: { ...view.origin, x: view.origin.x - offset } }, area, bounds, segments)
    }
  } else {
    const points = area.points.map(ground)
    const xs = points.map(p => p.x)
    for (const offset of copies(view, visible, Math.min(...xs), Math.max(...xs))) {
      const rays = points.map(({ x, y }) => screenRay(view, { x: x + offset, y }))
      rays.forEach((p, i) => edge(bounds, p, rays[(i + 1) % rays.length], segments))
    }
  }
  return segments
}

// Connect consecutive controls without closing the path or drawing a long
// chord across the map when the shortest link crosses a world boundary.
export function links(view: View, centers: Position[]) {
  const segments: Segment[] = []
  const bounds = planes(view)
  const visible = visibleWorldSpan(view)
  const points = drawingLine(centers).map(ground)
  for (let i = 1; i < points.length; i++) {
    const a = points[i - 1],
      b = points[i]
    for (const offset of copies(view, visible, Math.min(a.x, b.x), Math.max(a.x, b.x))) {
      edge(bounds, screenRay(view, { x: a.x + offset, y: a.y }), screenRay(view, { x: b.x + offset, y: b.y }), segments)
    }
  }
  return segments
}

export function visibleHandles(
  view: View,
  selection: Selection,
  visible = selection.kind === 'viewport' ? null : visibleWorldSpan(view),
) {
  return handles(selection).flatMap(({ id, point }) => {
    if (point.y < 0 || point.y > 1) return []
    return copies(view, visible, point.x, point.x).flatMap(offset => {
      const pixel = project(view, { x: point.x + offset, y: point.y })
      if (!pixel || pixel.x < 0 || pixel.y < 0 || pixel.x > view.width || pixel.y > view.height) return []
      return [{ id, pixel, offset }]
    })
  })
}
