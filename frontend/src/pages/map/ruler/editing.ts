import { arc, bearing, distance, hasThreePoints, samePoint, validateLine } from './geometry'
import type { Measurement, Placement, Point, Selection } from './types'

export const emptyMeasurement = (): Measurement => ({
  points: [],
  closed: false,
  mode: 'air',
  profile: null,
  elevation: false,
})

function editedLine(value: Measurement, points: Point[]): Measurement {
  return { ...value, points, closed: value.closed && hasThreePoints(points) }
}

export function placePoint(value: Measurement, placement: Placement, point: Point) {
  const points = value.points.slice()
  const index =
    placement.kind === 'append' ? points.length : placement.kind === 'move' ? placement.index : placement.index + 1
  points.splice(index, placement.kind === 'move' ? 1 : 0, point)
  return { next: editedLine(value, points), index }
}

export function removePoint(value: Measurement, index: number): Measurement {
  const points = value.points
    .filter((_, i) => i !== index)
    .filter((point, i, all) => !i || !samePoint(point, all[i - 1]))
  if (!points.length) return emptyMeasurement()
  if (value.closed && points.length > 1 && samePoint(points[0], points[points.length - 1])) points.pop()
  return editedLine(value, points)
}

export function toggleRing(value: Measurement): Measurement {
  const { points, closed } = value
  const repeatsStart = !closed && points.length > 1 && samePoint(points[0], points[points.length - 1])
  return { ...value, closed: !closed, points: repeatsStart ? points.slice(0, -1) : points }
}

export function selectedLeg(value: Measurement, selection: Selection | null) {
  if (selection?.kind === 'leg') return selection.index
  const n = value.points.length
  if (n < 2) return -1
  if (!selection) return value.closed ? n - 1 : n - 2
  return selection.index === 0 && value.closed ? n - 1 : Math.max(0, selection.index - 1)
}

export function direction(value: Measurement, index: number) {
  return index < 0 ? null : bearing(value.points[index], value.points[(index + 1) % value.points.length])
}

/** Preview only the affected legs. Never pass an unconfirmed target to routing or terrain. */
export function previewOf(value: Measurement, placement: Placement, point: Point) {
  const { next, index } = placePoint(value, placement, point)
  const { points, closed } = next
  const problem = validateLine(points, closed)
  if (problem || points.length < 2) return { problem, paths: [], reading: null }
  const current = selectedLeg(next, { kind: 'point', index })
  const paths: Point[][] = []
  let total = 0
  let length = 0
  for (let i = 0; i < points.length - (closed ? 0 : 1); i++) {
    const j = (i + 1) % points.length
    const meters = distance(points[i], points[j])
    if (i === index || j === index) paths.push(arc(points[i], points[j]))
    if (i === current) length = meters
    total += meters
  }
  return { problem: null, paths, reading: { length, total, closed, bearing: direction(next, current) } }
}
