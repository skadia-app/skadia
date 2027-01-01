import { describe, expect, it } from 'vitest'
import { latToWorldY, lngToWorldX, worldXToLng, worldYToLat } from '@/lib/webMercator'
import type { Position } from './drawnLine'
import { beginStroke, extendStroke, strokeLengthPx, strokeLine, strokePoints } from './freehandStroke'

const ZOOM = 15
/** The map shows a zoom level with tiles of 512 pixels, the world map functions count in 256. */
const ORIGIN = { x: lngToWorldX(12, ZOOM + 1), y: latToWorldY(47, ZOOM + 1) }

type Px = [x: number, y: number]
/** A place on the screen at `ZOOM`, counted from 12° E 47° N. */
const at = ([x, y]: Px): Position => ({
  lng: worldXToLng(ORIGIN.x + x, ZOOM + 1),
  lat: worldYToLat(ORIGIN.y + y, ZOOM + 1),
})
const toPx = ({ lng, lat }: Position): Px => [
  lngToWorldX(lng, ZOOM + 1) - ORIGIN.x,
  latToWorldY(lat, ZOOM + 1) - ORIGIN.y,
]
const rounded = (points: Position[]) => points.map(p => toPx(p).map(v => Math.round(v * 100) / 100 + 0))

function strokeOf(way: Px[], { from, zoom = ZOOM }: { from?: Px; zoom?: number } = {}) {
  const stroke = beginStroke(at(way[0]), zoom, from ? at(from) : null)
  for (const place of way.slice(1)) extendStroke(stroke, at(place), zoom)
  return stroke
}

/** How far a place is from the line through the points. */
function offset([x, y]: Px, line: Px[]) {
  return Math.min(
    ...line.slice(1).map(([bx, by], i) => {
      const [ax, ay] = line[i]
      const square = (bx - ax) ** 2 + (by - ay) ** 2
      const t = square && Math.min(1, Math.max(0, ((x - ax) * (bx - ax) + (y - ay) * (by - ay)) / square))
      return Math.hypot(x - ax - t * (bx - ax), y - ay - t * (by - ay))
    }),
  )
}

const straight = (length: number, y = 0): Px[] => Array.from({ length: length + 1 }, (_, x) => [x, y])
const circle: Px[] = Array.from({ length: 361 }, (_, i) => {
  const angle = (i * Math.PI) / 180
  return [100 * Math.cos(angle), 100 * Math.sin(angle)]
})

describe('the points of a stroke', () => {
  it('are two for a straight way with a slight tremble', () => {
    const trembling = straight(300).map(([x], i): Px => [x, i % 2 ? 0.6 : -0.6])
    expect(strokePoints(strokeOf(trembling))).toHaveLength(2)
  })

  it.each([
    ['a bend', straight(400).map(([x]): Px => [x, 60 * Math.sin(x / 40)])],
    ['a closed stroke', circle],
    ['a way back over itself', [...straight(200), ...straight(200).reverse()]],
  ])('stay within 1.5 pixels of the pointer for %s', (_, way) => {
    const points = strokePoints(strokeOf(way)).map(toPx)
    expect(points.length).toBeLessThan(way.length / 5)
    expect(Math.max(...way.map(place => offset(place, points)))).toBeLessThanOrEqual(1.5 + 1e-6)
    expect(points.at(-1)).toEqual([expect.closeTo(way.at(-1)![0], 4), expect.closeTo(way.at(-1)![1], 4)])
  })

  it('follow the pointer more closely at the highest zoom of the stroke', () => {
    const wave = straight(400).map(([x]): Px => [x, 3 * Math.sin(x / 10)])
    const stroke = strokeOf(wave.slice(0, 200))
    extendStroke(stroke, at(wave[200]), ZOOM + 2)
    for (const place of wave.slice(201)) extendStroke(stroke, at(place), ZOOM)
    const points = strokePoints(stroke).map(toPx)
    expect(Math.max(...wave.map(place => offset(place, points)))).toBeLessThanOrEqual(1.5 / 4 + 1e-6)
  })

  it('run on across the 180th meridian', () => {
    const stroke = beginStroke({ lng: 179.999, lat: 10 }, ZOOM, { lng: -180.0011, lat: 10 })
    extendStroke(stroke, { lng: -179.999, lat: 10 }, ZOOM)
    expect(strokePoints(stroke)).toEqual([{ lng: expect.closeTo(180.001, 9), lat: 10 }])
    expect(strokeLine(stroke)[0].lng).toBeCloseTo(179.9989, 9)
  })
})

describe('a stroke that joins a point', () => {
  it('leaves that point out and approaches the pointer over 40 pixels without a jump', () => {
    const stroke = strokeOf(straight(200), { from: [0, 8] })
    const line = strokeLine(stroke).map(toPx)
    expect(line[0]).toEqual([expect.closeTo(0, 4), expect.closeTo(8, 4)])
    expect(line[20][1]).toBeCloseTo(4, 4)
    expect(line[40][1]).toBeCloseTo(0, 4)
    const steps = line.slice(1).map(([, y], i) => Math.abs(y - line[i][1]))
    expect(Math.max(...steps)).toBeLessThan(0.21)
    expect(rounded(strokePoints(stroke))).toEqual([
      [expect.closeTo(40, -1), expect.closeTo(0, 0)],
      [200, 0],
    ])
  })

  it('ends where the pointer was released, however short it is', () => {
    expect(rounded(strokePoints(strokeOf(straight(10), { from: [0, 8] })))).toEqual([[10, 0]])
  })

  it('can begin and end at a point with less than 40 pixels between them', () => {
    const arc = straight(20).map(([x]): Px => [x, -10 * Math.sin((x / 20) * Math.PI)])
    const stroke = strokeOf(arc, { from: [-3, 4] })
    const line = strokeLine(stroke, at([24, 5])).map(toPx)
    expect(line[0]).toEqual([expect.closeTo(-3, 4), expect.closeTo(4, 4)])
    expect(line.at(-1)).toEqual([expect.closeTo(24, 4), expect.closeTo(5, 4)])
    const points = strokePoints(stroke, at([24, 5]))
    expect(points.length).toBeGreaterThan(0)
    // Neither of the two ends is repeated.
    expect(Math.min(...points.map(p => Math.hypot(toPx(p)[0] + 3, toPx(p)[1] - 4)))).toBeGreaterThan(2)
    expect(Math.min(...points.map(p => Math.hypot(toPx(p)[0] - 24, toPx(p)[1] - 5)))).toBeGreaterThan(2)
  })

  it('adds nothing between two points if it runs straight from one to the other', () => {
    expect(strokePoints(strokeOf(straight(100), { from: [0, 0] }), at([100, 0]))).toEqual([])
  })

  it('adds nothing if the pointer left the map at once', () => {
    expect(strokePoints(strokeOf([[3, 0]], { from: [0, 0] }))).toEqual([])
    expect(rounded(strokePoints(strokeOf([[3, 0]])))).toEqual([[3, 0]])
  })
})

it('measures a stroke in pixels of the screen', () => {
  expect(strokeLengthPx(strokeOf(straight(30)))).toBeCloseTo(30, 4)
  expect(strokeLengthPx(strokeOf([[5, 5]]))).toBe(0)
})
