/** Finds every part of a line that lies near the pointer. */
import { nearestPointOnPolyline } from '@/lib/catmull-rom'
import type { ScreenPoint } from './drawnLine'

/** A place on the line as the screen shows it. */
export interface ScreenPlace {
  /** The edge from this point of the line to the next one. */
  edge: number
  /** The part of the edge before the place, on the screen. */
  t: number
  at: ScreenPoint
}

/** A continuous part of the line within the circle. */
export interface LinePass {
  first: ScreenPlace
  last: ScreenPlace
  /** Of places at the same distance, the first one. */
  closest: ScreenPlace
}

const distance = (a: ScreenPoint, b: ScreenPoint) => Math.hypot(a[0] - b[0], a[1] - b[1])

/** A line that leaves the circle and comes back passes twice, such as the two sides of a hairpin bend. */
export function linePasses(line: readonly ScreenPoint[], centre: ScreenPoint, radius: number): LinePass[] {
  const passes: LinePass[] = []
  let pass: LinePass | null = null
  for (let edge = 0; edge + 1 < line.length; edge++) {
    const [a, b] = [line[edge], line[edge + 1]]
    const { t, point } = nearestPointOnPolyline(centre, [a, b])
    const offset = distance(point, centre)
    if (offset <= radius) {
      const closest: ScreenPlace = { edge, t, at: point }
      const [first, last] = crossings(a, b, centre, radius).map((t): ScreenPlace => ({ edge, t, at: along(a, b, t) }))
      if (!pass) {
        pass = { first, last, closest }
        passes.push(pass)
      } else if (offset < distance(pass.closest.at, centre)) pass.closest = closest
      pass.last = last
    }
    if (distance(b, centre) > radius) pass = null
  }
  return passes
}

const along = ([ax, ay]: ScreenPoint, [bx, by]: ScreenPoint, t: number): ScreenPoint => [
  ax + t * (bx - ax),
  ay + t * (by - ay),
]

/** Where an edge that touches the circle enters and leaves it, or begins and ends inside. */
function crossings(
  a: ScreenPoint,
  b: ScreenPoint,
  centre: ScreenPoint,
  radius: number,
): [enter: number, leave: number] {
  const [dx, dy] = [b[0] - a[0], b[1] - a[1]]
  const [cx, cy] = [centre[0] - a[0], centre[1] - a[1]]
  const square = dx * dx + dy * dy
  if (square === 0) return [0, 1]
  const middle = (cx * dx + cy * dy) / square
  const half = Math.sqrt(Math.max(0, middle * middle - (cx * cx + cy * cy - radius * radius) / square))
  return [Math.max(0, middle - half), Math.min(1, middle + half)]
}
