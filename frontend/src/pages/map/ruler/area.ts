import { EARTH_RADIUS_M } from '@/lib/geoUtils'
import { interpolate, samePoint, validateLine } from './geometry'
import type { Point } from './types'

type Vec = [number, number, number]
type Vertex = { point: Point; v: Vec }

// Roundoff in unit vectors, about 20 nanometres on the surface.
const EPS = 16 * Number.EPSILON

function vertex(point: Point): Vertex {
  const phi = point.lat * (Math.PI / 180)
  const lambda = point.lng * (Math.PI / 180)
  return { point, v: [Math.cos(phi) * Math.cos(lambda), Math.cos(phi) * Math.sin(lambda), Math.sin(phi)] }
}

function minus(a: Vec, b: Vec): Vec {
  return [a[0] - b[0], a[1] - b[1], a[2] - b[2]]
}

function dot(a: Vec, b: Vec) {
  return a[0] * b[0] + a[1] * b[1] + a[2] * b[2]
}

function cross(a: Vec, b: Vec): Vec {
  return [a[1] * b[2] - a[2] * b[1], a[2] * b[0] - a[0] * b[2], a[0] * b[1] - a[1] * b[0]]
}

// From b, both neighbours must lie on the same great circle in the same direction.
// Subtract before crossing to retain precision for short segments.
function retraces(a: Vertex, b: Vertex, c: Vertex) {
  if (samePoint(a.point, c.point)) return true
  const ba = minus(a.v, b.v)
  const bc = minus(c.v, b.v)
  const normal = cross(b.v, ba)
  if (dot(normal, cross(b.v, bc)) <= 0) return false
  return Math.abs(dot(normal, bc)) <= EPS * Math.sqrt(dot(ba, ba) + dot(bc, bc))
}

function reduceRing(points: Point[]): Vertex[] {
  const stack: Vertex[] = []
  let head = 0
  function append(c: Vertex) {
    // Removing a reversal leaves the unpaired portion as one shorter arc.
    while (stack.length - head >= 2 && retraces(stack.at(-2)!, stack.at(-1)!, c)) {
      stack.pop()
      // A computed subdivision can round differently on the return trip.
      const residual = minus(stack.at(-1)!.v, c.v)
      if (dot(residual, residual) <= EPS ** 2) return
    }
    stack.push(c)
  }
  for (const point of points) {
    const next = vertex(point)
    const prev = stack.at(-1)
    // Keep chords well-conditioned even for nearly antipodal endpoints.
    if (prev && dot(prev.v, next.v) < 0) append(vertex(interpolate(prev.point, point, 0.5)))
    append(next)
  }
  // Rotate a reversing start to the tail. Each rotation consumes at least one vertex.
  while (stack.length - head >= 4 && retraces(stack.at(-2)!, stack[head], stack[head + 1])) {
    append(stack[++head])
  }
  return stack.slice(head)
}

type Edge = { i: number; a: Vec; b: Vec; normal: Vec; low: Vec; high: Vec }

function edge(a: Vec, b: Vec, i: number): Edge {
  const chord = minus(b, a)
  // The maximum distance of the arc from the chord is 1 - cos(angle / 2).
  // Bound it from above by sin²(angle / 2), avoiding longitude discontinuities.
  const pad = dot(chord, chord) / 4 + EPS
  const low: Vec = [0, 0, 0]
  const high: Vec = [0, 0, 0]
  for (let k = 0; k < 3; k++) {
    low[k] = Math.min(a[k], b[k]) - pad
    high[k] = Math.max(a[k], b[k]) + pad
  }
  return { i, a, b, normal: cross(a, chord), low, high }
}

function side({ a, b, normal }: Edge, p: Vec) {
  const offset = minus(p, a)
  const value = dot(normal, offset)
  const tolerance = EPS * Math.sqrt(dot(normal, normal) + dot(offset, offset))
  if (Math.abs(value) > tolerance) return Math.sign(value)
  // A point in the plane lies on this short arc only inside the chord's diameter.
  return dot(offset, minus(p, b)) <= tolerance ? 0 : null
}

function intersects(first: Edge, second: Edge) {
  const c = side(first, second.a)
  const d = side(first, second.b)
  const a = side(second, first.a)
  const b = side(second, first.b)
  if (a === 0 || b === 0 || c === 0 || d === 0) return true
  if (a == null || b == null || c == null || d == null) return false
  // Both arcs must cross the other plane at the same one of the two antipodes.
  return a !== b && c !== d && a !== c
}

function widestAxis(edges: Edge[]) {
  // Sweep along the widest axis so dense local routes need few exact comparisons.
  const low = [...edges[0].low]
  const high = [...edges[0].high]
  for (const e of edges) {
    for (let k = 0; k < 3; k++) {
      low[k] = Math.min(low[k], e.low[k])
      high[k] = Math.max(high[k], e.high[k])
    }
  }
  const spans = high.map((value, k) => value - low[k])
  return spans.indexOf(Math.max(...spans))
}

function adjacent(a: Edge, b: Edge, count: number) {
  const gap = Math.abs(a.i - b.i)
  return gap === 1 || gap === count - 1
}

function simple(edges: Edge[]) {
  const axis = widestAxis(edges)
  const sorted = edges.slice().sort((a, b) => a.low[axis] - b.low[axis])
  for (const [i, a] of sorted.entries()) {
    for (let j = i + 1; j < sorted.length; j++) {
      const b = sorted[j]
      if (b.low[axis] > a.high[axis]) break
      if (adjacent(a, b, edges.length)) continue
      if (a.low.some((v, k) => v > b.high[k] || b.low[k] > a.high[k])) continue
      if (intersects(a, b)) return false
    }
  }
  return true
}

function solidAngle(edges: Edge[]) {
  // Sum oriented spherical triangles. A local anchor preserves tiny areas.
  // For global rings use the pole, whose antipode cannot occur on a valid arc.
  const start = edges[0].a
  const anchor: Vec = edges.some(({ b }) => dot(start, b) < 0) ? [0, 0, 1] : start
  // Compensate for lost low bits, particularly near the hemisphere boundary.
  let sum = 0
  let correction = 0
  for (const { a, b } of edges) {
    const determinant = dot(anchor, cross(minus(a, anchor), minus(b, anchor)))
    const angle = 2 * Math.atan2(determinant, 1 + dot(anchor, a) + dot(a, b) + dot(b, anchor)) - correction
    const next = sum + angle
    correction = next - sum - angle
    sum = next
  }
  const angle = Math.abs(sum) % (4 * Math.PI)
  return Math.min(angle, 4 * Math.PI - angle)
}

type AreaResult =
  | { area: number; ring: Point[]; reason?: never }
  | { area: null; ring: null; reason: 'empty' | 'crossing' | 'ambiguous' }

function noArea(reason: NonNullable<AreaResult['reason']>): AreaResult {
  return { area: null, ring: null, reason }
}

/** The path and the returned fill ring both include the repeated start. */
export function measureArea(path: Point[]): AreaResult {
  const points = path.filter((point, i) => !i || !samePoint(point, path[i - 1]))
  if (points.length < 4 || !samePoint(points[0], points.at(-1)!) || validateLine(points, false))
    return noArea('ambiguous')
  points[points.length - 1] = points[0]
  const ring = reduceRing(points)
  if (ring.length < 4) return noArea('empty')
  const edges = ring.slice(1).map(({ v }, i) => edge(ring[i].v, v, i))
  if (!simple(edges)) return noArea('crossing')
  const angle = solidAngle(edges)
  if (!(angle > 0)) return noArea('empty')
  if (Math.abs(angle - 2 * Math.PI) <= EPS * Math.PI) return noArea('ambiguous')
  return { area: angle * EARTH_RADIUS_M ** 2, ring: ring.map(({ point }) => point) }
}
