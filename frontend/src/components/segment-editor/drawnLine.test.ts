import { describe, expect, it } from 'vitest'
import {
  appendPoint,
  appendStroke,
  aroundPoint,
  connectPoints,
  insertionAtPosition,
  insertPoint,
  isFull,
  MAX_LINE_POINTS,
  movePoint,
  pointAtPosition,
  removePoint,
  reverseLine,
  shownPoints,
  type DrawnLine,
  type FixedEnds,
  type Position,
  type ScreenPoint,
} from './drawnLine'
import { measureCourse } from './measuredCourse'

const toScreen = ({ lng, lat }: Position): ScreenPoint => [lng * 1000, lat * 1000]
const lineOf = (...positions: [number, number][]): DrawnLine =>
  positions.reduce<DrawnLine>((line, [lng, lat], i) => appendPoint(line, i + 1, { lng, lat }), [])

describe('changing the line', () => {
  const line = lineOf([12, 47], [12.1, 47], [12.2, 47.1])

  it('returns the same line when there is nothing to do', () => {
    expect(movePoint(line, 2, { lng: 12.1, lat: 47 })).toBe(line)
    expect(removePoint(line, 9)).toBe(line)
    expect(reverseLine(lineOf([12, 47])).length).toBe(1)
    const full = Array.from({ length: MAX_LINE_POINTS }, (_, i) => ({ id: i, lng: i / 100, lat: 0 }))
    expect(isFull(full)).toBe(true)
    expect(insertPoint(full, 3, 999, { lng: 1, lat: 1 })).toBe(full)
  })

  it('keeps the points when the line is reversed', () => {
    expect(reverseLine(line)).toEqual([line[2], line[1], line[0]])
  })
})

describe('a freehand stroke', () => {
  const nextId = () => {
    let id = 100
    return () => ++id
  }
  const positions = (count: number): Position[] => Array.from({ length: count }, (_, i) => ({ lng: 12, lat: i / 1000 }))

  it('continues the line until it is full', () => {
    const line = appendStroke(lineOf([12, 47]), positions(3), nextId())
    expect(line.map(p => [p.id, p.freehand])).toEqual([
      [1, undefined],
      [101, true],
      [102, true],
      [103, true],
    ])
    const full = appendStroke(line, positions(MAX_LINE_POINTS), nextId())
    expect(full).toHaveLength(MAX_LINE_POINTS)
    expect(appendStroke(full, positions(1), nextId())).toBe(full)
    expect(appendStroke(line, [], nextId())).toBe(line)
  })

  it('has points that count as placed once they are moved', () => {
    const line = appendStroke([], positions(2), nextId())
    expect(movePoint(line, 101, line[0])).toBe(line)
    expect(movePoint(line, 101, { lng: 13, lat: 0 }).map(p => p.freehand)).toEqual([undefined, true])
  })
})

describe('the points that can be taken hold of', () => {
  /** A placed point at 0, then a stroke; a unit is a pixel. */
  const line: DrawnLine = [0, 10, 40, 80, 90, 130].map((x, i) => ({
    id: i,
    lng: x / 1000,
    lat: 0,
    ...(i > 0 && { freehand: true as const }),
  }))
  const shown = (options: Partial<Parameters<typeof shownPoints>[0]> = {}, spacing = 24) =>
    shownPoints({ path: connectPoints(line, options.fixed), tool: 'points', ...options }, toScreen, spacing).map(
      p => p.id,
    )

  it('are placed ones, start, finish, the selected one and those with enough room', () => {
    expect(shown()).toEqual([0, 2, 5])
    expect(shown({}, 10)).toEqual([0, 1, 2, 3, 4, 5])
    expect(shown({}, 31)).toEqual([0, 5])
    expect(shown({ selectedId: 4 })).toEqual([0, 2, 4, 5])
  })

  it('are never those of a stroke while the freehand tool is on', () => {
    expect(shown({ tool: 'freehand' }, 1)).toEqual([0, 5])
    expect(shown({ tool: 'freehand', selectedId: 2 }, 1)).toEqual([0, 2, 5])
  })

  it('count fixed ends as neighbours, and only a free end as an end', () => {
    const stroke = line.slice(1)
    const ends = (fixed: { from: [number, number]; to?: [number, number] }, tool: 'points' | 'freehand' = 'points') =>
      shownPoints({ path: connectPoints(stroke, fixed), fixed, tool }, toScreen, 24).map(p => p.id)
    expect(ends({ from: [0, 0] })).toEqual([2, 5])
    expect(ends({ from: [-0.02, 0] })).toEqual([1, 2, 5])
    expect(ends({ from: [-0.02, 0], to: [0.14, 0] })).toEqual([1, 2])
    expect(ends({ from: [-0.02, 0], to: [0.2, 0] })).toEqual([1, 2, 5])
    expect(ends({ from: [-0.02, 0], to: [0.2, 0] }, 'freehand')).toEqual([])
  })
})

describe('connecting the points', () => {
  it('runs straight from point to point', () => {
    const { coords, mapCoords, pointIndex } = connectPoints(lineOf([12, 47], [12.01, 47], [12.02, 47.01]))
    expect(mapCoords).toEqual([
      [12, 47],
      [12.01, 47],
      [12.02, 47.01],
    ])
    expect(pointIndex).toEqual([0, 1, 2])
    const corner = coords.findIndex(([lng]) => lng === 12.01)
    expect([coords[0], coords[corner], coords.at(-1)]).toEqual(mapCoords)
    expect(coords.slice(0, corner).every(([, lat]) => lat === 47)).toBe(true)
    expect(coords.slice(corner).every(([lng, lat]) => Math.abs(lng - 12.01 - (lat - 47)) < 1e-9)).toBe(true)
  })

  it.each([
    [0.01, 5],
    [10, 200],
  ])('has points close together, but at most 4,000, on a line of %d degrees', (degrees, spacingM) => {
    const { coords } = connectPoints(lineOf([179.995, 47], [179.995 + degrees, 47], [179.995 + degrees, 47.001]))
    const gaps = measureCourse(coords).distancesM.map((m, i, all) => m - (all[i - 1] ?? 0))
    expect(Math.max(...gaps)).toBeLessThanOrEqual(spacingM)
    expect(coords.length).toBeLessThanOrEqual(4000)
    expect(coords.every(([lng]) => Math.abs(lng) <= 180)).toBe(true)
  })

  it('leaves the line as it is when another point follows', () => {
    const line = lineOf([12, 47], [12.01, 47], [12.02, 47.01])
    const { coords } = connectPoints(line)
    const longer = connectPoints(appendPoint(line, 4, { lng: 12, lat: 47.02 }))
    expect(longer.coords.slice(0, coords.length)).toEqual(coords)
  })

  it('counts points at the same place once, also in the next copy of the world', () => {
    const { mapCoords, mapPoints, pointIndex } = connectPoints(lineOf([12, 47], [12, 47], [372, 47], [12.1, 47]))
    expect(mapCoords).toEqual([
      [12, 47],
      [12.1, 47],
    ])
    expect(mapPoints.map(p => p.lng)).toEqual([12, 12, 12, 12.1])
    expect(pointIndex).toEqual([0, 0, 0, 1])
  })
})

describe('leaving out the lines beside a point', () => {
  const [a, b, c]: [number, number][] = [
    [12, 47],
    [12.01, 47],
    [12.02, 47.01],
  ]
  const restOf = (line: DrawnLine, id: number, fixed?: FixedEnds) =>
    aroundPoint(connectPoints(line, fixed), id, fixed)?.rest

  it('keeps nothing beyond an open end', () => {
    expect(restOf(lineOf(a, b, c), 1)).toEqual([[], [b, c]])
    expect(restOf(lineOf(a, b, c), 2)).toEqual([[a], [c]])
    expect(restOf(lineOf(a, b, c), 3)).toEqual([[a, b], []])
    expect(restOf(lineOf(a), 1)).toEqual([[], []])
    expect(restOf(lineOf(a), 9)).toBeUndefined()
  })

  it('keeps the fixed ends', () => {
    expect(restOf(lineOf(b), 1, { from: a, to: c })).toEqual([[a], [c]])
    expect(restOf(lineOf(b), 1, { from: a })).toEqual([[a], []])
  })

  it('keeps the other point at the same place', () => {
    expect(restOf(lineOf(a, b, b, c), 2)).toEqual([[a], [b, c]])
    expect(restOf(lineOf(a, b, b, c), 3)).toEqual([[a, b], [c]])
    expect(restOf(lineOf(a), 1, { from: a, to: c })).toEqual([[a], [c]])
    expect(restOf(lineOf(c), 1, { from: a, to: c })).toEqual([[a], [c]])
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
    const path = connectPoints(lineOf([0, 0], [0.1, 0], [0.1, 0.1]))
    expect(insertionAtPosition(path, toScreen, [1, 5], 10)?.index).toBe(1)
    expect(insertionAtPosition(path, toScreen, [101, 80], 10)?.index).toBe(2)
    expect(insertionAtPosition(path, toScreen, [50, 60], 10)).toBeNull()
    expect(insertionAtPosition(connectPoints(lineOf([0, 0])), toScreen, [0, 0], 10)).toBeNull()
  })
})

it('saves longitudes within range but shows a continuous line across the 180th meridian', () => {
  const { mapCoords, coords } = connectPoints(lineOf([179.99, 10], [180.01, 10]))
  expect(mapCoords.at(-1)).toEqual([expect.closeTo(180.01, 9), 10])
  expect(coords.at(-1)).toEqual([expect.closeTo(-179.99, 9), 10])
})

it('keeps placed points on the line when one was placed in the next copy of the world', () => {
  const path = connectPoints(lineOf([179.99, 10], [-179.99, 10]))
  expect(path.mapPoints.map(p => p.lng)).toEqual([179.99, expect.closeTo(180.01, 9)])
  expect(pointAtPosition(path.mapPoints, toScreen, [180_010, 10_000], 2)?.id).toBe(2)
})

it('keeps fixed cuts exact and outside the placed points and insertion indices', () => {
  const from: [number, number] = [179.999987654, 1]
  const to: [number, number] = [-179.999987654, 1]
  const empty = connectPoints([], { from, to })
  expect(empty.coords).toEqual([from, to])
  expect(empty.mapPoints).toEqual([])
  const piece = connectPoints(lineOf([180, 1.001]), { from, to })
  expect(piece.coords[0]).toEqual(from)
  expect(piece.coords.at(-1)).toEqual(to)
  expect(piece.mapPoints).toHaveLength(1)
  expect(piece.pointIndex).toHaveLength(1)
  expect(insertionAtPosition(piece, toScreen, toScreen({ lng: 180, lat: 1.001 }), 1)?.index).toBe(0)
  expect(insertionAtPosition(piece, toScreen, toScreen({ lng: from[0], lat: 1 }), 1)?.index).toBe(0)
  expect(insertionAtPosition(piece, toScreen, toScreen({ lng: to[0] + 360, lat: 1 }), 1)?.index).toBe(1)
})

it('counts a placed point on a fixed end once and keeps the end exact', () => {
  const from: [number, number] = [12, 47]
  const to: [number, number] = [12.001, 47]
  const { mapCoords, pointIndex, coords } = connectPoints(
    lineOf([12, 47.00000001], [12.0005, 47.001], [12.00100001, 47]),
    { from, to },
  )
  expect(mapCoords).toEqual([from, [12.0005, 47.001], to])
  expect(pointIndex).toEqual([0, 1, 2])
  expect([coords[0], coords.at(-1)]).toEqual([from, to])
  expect(connectPoints(lineOf(from), { from, to: from }).mapCoords).toEqual([from, from])
})
