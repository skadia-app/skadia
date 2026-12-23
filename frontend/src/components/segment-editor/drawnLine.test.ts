import { describe, expect, it } from 'vitest'
import { MAX_LINE_POINTS } from '@/lib/catmull-rom'
import {
  appendPoint,
  insertionAtPosition,
  insertPoint,
  isFull,
  movePoint,
  pointAtPosition,
  removePoint,
  reverseLine,
  setCorner,
  smoothDrawnLine,
  type DrawnLine,
  type Position,
  type ScreenPoint,
} from './drawnLine'

const toScreen = ({ lng, lat }: Position): ScreenPoint => [lng * 1000, lat * 1000]
const lineOf = (...positions: [number, number][]): DrawnLine =>
  positions.reduce<DrawnLine>((line, [lng, lat], i) => appendPoint(line, i + 1, { lng, lat }), [])

describe('changing the line', () => {
  const line = lineOf([12, 47], [12.1, 47], [12.2, 47.1])

  it('returns the same line when there is nothing to do', () => {
    expect(movePoint(line, 2, { lng: 12.1, lat: 47 })).toBe(line)
    expect(setCorner(line, 2, false)).toBe(line)
    expect(removePoint(line, 9)).toBe(line)
    expect(reverseLine(lineOf([12, 47])).length).toBe(1)
    const full = Array.from({ length: MAX_LINE_POINTS }, (_, i) => ({ id: i, lng: i / 100, lat: 0, corner: false }))
    expect(isFull(full)).toBe(true)
    expect(insertPoint(full, 3, 999, { lng: 1, lat: 1 })).toBe(full)
  })

  it('keeps the point with its corner when the line is reversed', () => {
    const reversed = reverseLine(setCorner(line, 1, true))
    expect(reversed.map(p => [p.id, p.corner])).toEqual([
      [3, false],
      [2, false],
      [1, true],
    ])
  })
})

describe('finding points on the screen', () => {
  it('takes the nearest point, and the one placed later at the same distance', () => {
    const line = lineOf([1, 1], [1.008, 1], [1, 1])
    expect(pointAtPosition(line, toScreen, [1000, 1000], 10)?.id).toBe(3)
    expect(pointAtPosition(reverseLine(line), toScreen, [1000, 1000], 10)?.id).toBe(3)
    expect(pointAtPosition(line, toScreen, [1006, 1000], 10)?.id).toBe(2)
    expect(pointAtPosition(line, toScreen, [1030, 1000], 10)).toBeNull()
  })

  it('finds the place in the line between the right two points', () => {
    const smooth = smoothDrawnLine(lineOf([0, 0], [0.1, 0], [0.1, 0.1]))
    expect(insertionAtPosition(smooth, toScreen, [1, 5], 10)?.index).toBe(1)
    expect(insertionAtPosition(smooth, toScreen, [101, 80], 10)?.index).toBe(2)
    expect(insertionAtPosition(smooth, toScreen, [50, 60], 10)).toBeNull()
    expect(insertionAtPosition(smoothDrawnLine(lineOf([0, 0])), toScreen, [0, 0], 10)).toBeNull()
  })
})

it('saves longitudes within range but shows a continuous line across the 180th meridian', () => {
  const { mapCoords, coords } = smoothDrawnLine(lineOf([179.99, 10], [180.01, 10]))
  expect(mapCoords.at(-1)).toEqual([expect.closeTo(180.01, 9), 10])
  expect(coords.at(-1)).toEqual([expect.closeTo(-179.99, 9), 10])
})

it('keeps placed points on the line when one was placed in the next copy of the world', () => {
  const smooth = smoothDrawnLine(lineOf([179.99, 10], [-179.99, 10]))
  expect(smooth.mapPoints.map(p => p.lng)).toEqual([179.99, expect.closeTo(180.01, 9)])
  expect(pointAtPosition(smooth.mapPoints, toScreen, [180_010, 10_000], 2)?.id).toBe(2)
})
