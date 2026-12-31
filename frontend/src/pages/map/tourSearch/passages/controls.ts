import { distance } from '../../ruler/geometry'
import { visibleHandles, visibleWorldSpan } from '../outline'
import { ground, type Position, type View } from '../projection'
import type { Circle } from '../selection'

export type PassageControl = { center: Position; radiusM: number }
export const maxControls = 20
export const minRadius = 1
export const maxRadius = 5000

export function controlCircle({ center, radiusM }: PassageControl): Circle {
  return { kind: 'circle', area: { kind: 'circle', center, radiusM }, bearing: Math.PI / 2 }
}

export function label(index: number, length: number) {
  return index === 0 ? 'A' : index === length - 1 ? 'B' : String(index)
}

export function validRadius(radius: number) {
  return radius >= minRadius && radius <= maxRadius
}

export function conflicts(points: Circle[]) {
  const overlaps = new Set<number>()
  for (const [i, { area: a }] of points.entries()) {
    for (let j = 0; j < i; j++) {
      const b = points[j].area
      const metres = distance({ lng: a.center[0], lat: a.center[1] }, { lng: b.center[0], lat: b.center[1] })
      // Include tangencies even after projection round-off.
      if (metres <= a.radiusM + b.radiusM + 1e-7) {
        overlaps.add(j)
        overlaps.add(i)
      }
    }
  }
  return overlaps
}

export function validSequence(points: Circle[]) {
  return (
    points.length >= 2 &&
    points.length <= maxControls &&
    points.every(({ area: { center, radiusM } }) => {
      const { y } = ground(center)
      return Math.abs(center[0]) <= 180 && y >= 0 && y <= 1 && validRadius(radiusM)
    }) &&
    !conflicts(points).size
  )
}

export function grips(view: View, points: Circle[]) {
  const visible = points.length ? visibleWorldSpan(view) : null
  return points.flatMap((circle, index) => {
    const handles = visibleHandles(view, circle, visible)
    // Keep the label and center draggable when the entire circle fits
    // inside its marker. Precise radius edits remain available in the list.
    return handles
      .filter(
        ({ id, pixel }) =>
          id === 'center' ||
          !handles.some(
            other => other.id === 'center' && Math.hypot(pixel.x - other.pixel.x, pixel.y - other.pixel.y) < 18,
          ),
      )
      .map(({ id, pixel, offset }) => ({ index, handle: id, pixel, offset }))
  })
}
