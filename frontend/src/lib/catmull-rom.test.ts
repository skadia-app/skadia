import { describe, it, expect } from 'vitest'
import { haversineM } from './geoUtils'
import {
  catmullRom,
  MAX_LINE_POINTS,
  nearestPointOnPolyline,
  normalizeLng,
  polylineDistanceM,
  smoothLine,
  type LatLng,
  type LinePoint,
  type SmoothLine,
} from './catmull-rom'

describe('catmullRom', () => {
  it('returns a straight line for 2 points', () => {
    const result = catmullRom(
      [
        [0, 0],
        [1, 1],
      ],
      10,
    )
    // First point should be [0, 0], last should be [1, 1]
    expect(result[0][0]).toBeCloseTo(0, 5)
    expect(result[0][1]).toBeCloseTo(0, 5)
    expect(result[result.length - 1][0]).toBeCloseTo(1, 5)
    expect(result[result.length - 1][1]).toBeCloseTo(1, 5)
    // All points should lie on the line y = x
    for (const [x, y] of result) {
      expect(x).toBeCloseTo(y, 5)
    }
  })

  it('returns a smooth curve through all 4 control points', () => {
    const input: [number, number][] = [
      [0, 0],
      [1, 2],
      [3, 3],
      [4, 0],
    ]
    const result = catmullRom(input, 20)
    // Should have many interpolated points
    expect(result.length).toBeGreaterThan(input.length)
    // The spline must pass through each original control point
    for (const cp of input) {
      const closest = result.reduce(
        (best, pt) => {
          const d = Math.hypot(pt[0] - cp[0], pt[1] - cp[1])
          return d < best.d ? { d, pt } : best
        },
        { d: Infinity, pt: result[0] },
      )
      expect(closest.d).toBeLessThan(0.01)
    }
  })

  it('returns a copy of input for 0 or 1 points', () => {
    expect(catmullRom([])).toEqual([])
    expect(catmullRom([[5, 10]])).toEqual([[5, 10]])
  })
})

describe('nearestPointOnPolyline', () => {
  it('finds the projection on a segment', () => {
    // Horizontal line from (0,0) to (10,0)
    const points: [number, number][] = [
      [0, 0],
      [10, 0],
    ]
    const target: [number, number] = [5, 3]
    const result = nearestPointOnPolyline(target, points)
    expect(result.insertAfter).toBe(0)
    expect(result.t).toBeCloseTo(0.5, 5)
    expect(result.point[0]).toBeCloseTo(5, 5)
    expect(result.point[1]).toBeCloseTo(0, 5)
  })

  it('clamps to segment endpoints', () => {
    const points: [number, number][] = [
      [0, 0],
      [10, 0],
    ]
    // Target far beyond the end
    const result = nearestPointOnPolyline([20, 0], points)
    expect(result.t).toBeCloseTo(1, 5)
    expect(result.point[0]).toBeCloseTo(10, 5)
  })

  it('finds the correct segment in a multi-segment polyline', () => {
    const points: [number, number][] = [
      [0, 0],
      [10, 0],
      [10, 10],
    ]
    const target: [number, number] = [10, 5]
    const result = nearestPointOnPolyline(target, points)
    expect(result.insertAfter).toBe(1) // second segment
    expect(result.point[0]).toBeCloseTo(10, 5)
    expect(result.point[1]).toBeCloseTo(5, 5)
  })
})

describe('polylineDistanceM', () => {
  it('computes ~111 km between 1 degree latitude', () => {
    // 1 degree of latitude at the equator ≈ 111.195 km
    const points: [number, number][] = [
      [0, 0],
      [1, 0],
    ]
    const dist = polylineDistanceM(points)
    expect(dist).toBeGreaterThan(110_000)
    expect(dist).toBeLessThan(112_000)
  })

  it('returns 0 for empty or single-point polyline', () => {
    expect(polylineDistanceM([])).toBe(0)
    expect(polylineDistanceM([[47, 11]])).toBe(0)
  })

  it('sums multi-segment distances', () => {
    const points: [number, number][] = [
      [0, 0],
      [1, 0],
      [2, 0],
    ]
    const dist = polylineDistanceM(points)
    // Should be ~222 km (2 degrees)
    expect(dist).toBeGreaterThan(220_000)
    expect(dist).toBeLessThan(224_000)
  })
})

describe('smoothLine', () => {
  const M_PER_DEGREE = (6_371_000 * Math.PI) / 180

  /** Points given in metres east and north of an invented place. */
  function placed(metres: [number, number][], lat = 47, lng = 11): LinePoint[] {
    const mPerLng = M_PER_DEGREE * Math.cos((lat * Math.PI) / 180)
    return metres.map(([x, y]) => ({ latLng: [lat + y / M_PER_DEGREE, lng + x / mPerLng] }))
  }

  function toMetres(line: LatLng[], lat = 47, lng = 11): [number, number][] {
    const mPerLng = M_PER_DEGREE * Math.cos((lat * Math.PI) / 180)
    return line.map(([pLat, pLng]) => [(pLng - lng) * mPerLng, (pLat - lat) * M_PER_DEGREE])
  }

  function distanceToChord([x, y]: [number, number], a: [number, number], b: [number, number]): number {
    return Math.abs((b[0] - a[0]) * (a[1] - y) - (a[0] - x) * (b[1] - a[1])) / Math.hypot(b[0] - a[0], b[1] - a[1])
  }

  function crossesItself(line: [number, number][]): boolean {
    const side = (a: [number, number], b: [number, number], c: [number, number]) =>
      (b[0] - a[0]) * (c[1] - a[1]) - (b[1] - a[1]) * (c[0] - a[0])
    for (let i = 0; i + 1 < line.length; i++) {
      for (let j = i + 2; j + 1 < line.length; j++) {
        const [a, b, c, d] = [line[i], line[i + 1], line[j], line[j + 1]]
        if (side(a, b, c) * side(a, b, d) < 0 && side(c, d, a) * side(c, d, b) < 0) return true
      }
    }
    return false
  }

  const corner = (points: LinePoint[], ...indexes: number[]) =>
    points.map((p, i) => (indexes.includes(i) ? { ...p, corner: true } : p))

  it('returns nothing for no point and the point itself for one', () => {
    expect(smoothLine([])).toEqual({ line: [], pointIndex: [] })
    expect(smoothLine([{ latLng: [47, 11] }])).toEqual({ line: [[47, 11]], pointIndex: [0] })
  })

  it('keeps latitude and longitude apart and lies on every given point', () => {
    const points = placed([
      [0, 0],
      [30, 40],
      [400, 60],
      [410, -300],
    ])
    const { line, pointIndex } = smoothLine(points)

    expect(pointIndex).toHaveLength(4)
    points.forEach(({ latLng }, i) => {
      const [lat, lng] = line[pointIndex[i]]
      expect(haversineM(lat, lng, latLng[0], latLng[1])).toBeLessThan(0.1)
    })
    expect(line.every(([lat, lng]) => lat > 46 && lat < 48 && lng > 10 && lng < 12)).toBe(true)
  })

  it('has a point about every 5 metres', () => {
    const { line } = smoothLine(
      placed([
        [0, 0],
        [100, 0],
        [130, 90],
      ]),
    )
    for (let i = 1; i < line.length; i++) {
      expect(haversineM(line[i - 1][0], line[i - 1][1], line[i][0], line[i][1])).toBeLessThan(7)
    }
    expect(line.length).toBeLessThan(60)
  })

  it.each([
    {
      name: 'two points',
      metres: [
        [0, 0],
        [90, 30],
      ],
    },
    {
      name: 'three points at uneven distances',
      metres: [
        [0, 0],
        [30, 10],
        [900, 300],
      ],
    },
  ] as { name: string; metres: [number, number][] }[])('stays straight for $name on a line', ({ metres }) => {
    const line = toMetres(smoothLine(placed(metres)).line)
    for (const point of line) expect(distanceToChord(point, metres[0], metres[metres.length - 1])).toBeLessThan(0.01)
  })

  it('is straight between two corners and round elsewhere', () => {
    const metres: [number, number][] = [
      [0, 0],
      [50, 80],
      [150, 80],
      [200, 0],
    ]
    const round = smoothLine(placed(metres))
    const cornered = smoothLine(corner(placed(metres), 1, 2))
    const bulge = ({ line, pointIndex }: SmoothLine) =>
      Math.max(
        ...toMetres(line.slice(pointIndex[1], pointIndex[2] + 1)).map(p => distanceToChord(p, metres[1], metres[2])),
      )

    expect(bulge(round)).toBeGreaterThan(3)
    expect(bulge(cornered)).toBeLessThan(0.01)
  })

  it('neither crosses itself nor overshoots in a hairpin with uneven distances', () => {
    const hairpin: [number, number][] = [
      [0, 0],
      [370, 0],
      [420, 0],
      [40, 10],
    ]
    const smooth = toMetres(smoothLine(placed(hairpin)).line)
    const farthestEast = (line: [number, number][]) => Math.max(...line.map(([x]) => x))

    expect(crossesItself(catmullRom(hairpin, 40))).toBe(true)
    expect(crossesItself(smooth)).toBe(false)
    expect(farthestEast(catmullRom(hairpin, 40))).toBeGreaterThan(425)
    expect(farthestEast(smooth)).toBeLessThan(421)
  })

  it.each([0, 47, 65])('draws a shape that is symmetric in metres symmetrically at latitude %d', lat => {
    // The second half mirrors the first at the diagonal, so east and north must count alike.
    const { line } = smoothLine(
      placed(
        [
          [0, 0],
          [200, 20],
          [250, 250],
          [20, 200],
          [0, 0],
        ],
        lat,
      ),
    )
    const metres = toMetres(line, lat)
    metres.forEach(([x, y], i) => {
      const [mirrorX, mirrorY] = metres[metres.length - 1 - i]
      expect(Math.hypot(x - mirrorY, y - mirrorX)).toBeLessThan(0.1)
    })
  })

  it('counts repeated points once and keeps their corner', () => {
    const metres: [number, number][] = [
      [0, 0],
      [50, 80],
      [50, 80],
      [150, 80],
    ]
    const { line, pointIndex } = smoothLine(corner(placed(metres), 2, 3))

    expect(line.flat().every(Number.isFinite)).toBe(true)
    expect(pointIndex[1]).toBe(pointIndex[2])
    expect(line).toEqual(smoothLine(corner(placed([metres[0], metres[1], metres[3]]), 1, 2)).line)
    expect(smoothLine(placed([metres[1], metres[2]])).line).toHaveLength(1)
  })

  it.each([
    { name: '30 km', count: 40, step: 770 },
    { name: 'as many points as allowed', count: MAX_LINE_POINTS, step: 3 },
    { name: 'as many points as allowed, far apart', count: MAX_LINE_POINTS, step: 400 },
  ])('stays below 4000 points for $name', ({ count, step }) => {
    const zigzag = Array.from({ length: count }, (_, i): [number, number] => [i * step, i % 2 === 0 ? 0 : step / 3])
    const { line, pointIndex } = smoothLine(placed(zigzag))

    expect(line.length).toBeLessThan(4000)
    expect(line.flat().every(Number.isFinite)).toBe(true)
    expect(new Set(pointIndex).size).toBe(count)
  })

  it('continues across the 180th meridian', () => {
    const { line } = smoothLine([{ latLng: [10, 179.999] }, { latLng: [10.001, -179.999] }, { latLng: [10, -179.997] }])

    expect(line.every(([, lng]) => lng >= 179.999 && lng <= 180.0031)).toBe(true)
    expect(normalizeLng(line[line.length - 1][1])).toBeCloseTo(-179.997, 9)
    expect([-180, 0, 180, 190, -190, 540].map(normalizeLng)).toEqual([-180, 0, 180, -170, 170, -180])
  })
})
