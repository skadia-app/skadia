import { describe, expect, it } from 'vitest'
import { EARTH_RADIUS_M } from '@/lib/geoUtils'
import { measureArea } from './area'
import { interpolate } from './geometry'

const p = (lat: number, lng: number) => ({ lat, lng })
const a = p(0, 0)
const b = p(0, 1)
const c = p(1, 1)
const d = p(1, 0)
const box = [a, b, c, d, a]

function areaOf(path: typeof box) {
  const result = measureArea(path)
  if (result.area === null) throw new Error(result.reason)
  return result.area
}

describe('spherical area', () => {
  it('measures a spherical triangle in either direction and ignores repeated seams', () => {
    // At right angles with equal legs, tan(excess / 2) = tan(leg / 2)².
    const expected = 2 * Math.atan(Math.tan(Math.PI / 360) ** 2) * EARTH_RADIUS_M ** 2
    const triangle = [a, b, b, d, a, a]
    expect(measureArea(triangle).area).toBeCloseTo(expected, 4)
    expect(measureArea(triangle.reverse()).area).toBeCloseTo(expected, 4)
  })

  it('retains a small positive triangle away from the equator', () => {
    const start = p(60, 35)
    const result = measureArea([start, p(60, 35.0000001), p(60.0000001, 35), start])
    expect(result.area).toBeCloseTo(0.25 * ((EARTH_RADIUS_M * Math.PI) / 1.8e9) ** 2, 10)
  })

  it('uses the small region across the dateline, including a seam at ±180', () => {
    const ring = [p(0, 180), p(0, -179.5), p(1, -179.5), p(1, 179.5), p(0, 179.5), p(0, -180)]
    expect(measureArea(ring).area).toBeCloseTo(areaOf(box), 2)
  })

  it('handles a cap surrounding a pole and a ring containing antipodal non-neighbours', () => {
    const cap = [p(70, 0), p(70, 120), p(70, -120), p(70, 0)]
    const area = areaOf(cap)
    expect(area).toBeGreaterThan(0)
    expect(area).toBeLessThan(2 * Math.PI * EARTH_RADIUS_M ** 2 * (1 - Math.sin((70 * Math.PI) / 180)))
    expect(measureArea(cap.reverse()).area).toBeCloseTo(area, 1)
    const lune = [a, p(0, 90), p(0, 180), p(45, 90), a]
    expect(measureArea(lune).area).toBeCloseTo((Math.PI * EARTH_RADIUS_M ** 2) / 2, 0)
  })

  it('accepts a dense boundary with collinear subdivisions', () => {
    const count = 10_000
    const base = Array.from({ length: count }, (_, i) => p(0, i / count))
    expect(measureArea([...base, b, c, d, a]).area).toBeCloseTo(areaOf(box), 3)
  })
})

describe('immediate retracing', () => {
  it('removes nested and partially retraced spurs without changing the original line', () => {
    const path = [a, p(0, 2), p(0, 3), p(1, 3), p(0, 3), p(0, 1.5), b, c, d, a]
    expect(measureArea(path)).toEqual(measureArea(box))
    expect(path).toHaveLength(10)
    expect(measureArea(path.reverse()).area).toBeCloseTo(areaOf(box), 3)
  })

  it('reduces unequal subdivisions of an oblique great circle through the start', () => {
    const tip = p(-2, -3)
    const path = [tip, interpolate(tip, a, 0.3), ...box, interpolate(a, tip, 0.9), tip]
    expect(measureArea(path)).toEqual(measureArea(box))
    expect(measureArea(path.reverse()).area).toBeCloseTo(areaOf(box), 3)
  })

  it('cancels a long spur even when the two computed midpoints round differently', () => {
    expect(measureArea([a, p(-67, -105), ...box])).toEqual(measureArea(box))
  })

  it('keeps a nearby separate return path', () => {
    const path = [a, b, p(0.00000001, 1), p(0.00000001, 0), a]
    expect(measureArea(path).ring).toEqual(path)
  })
})

describe('ambiguous boundaries', () => {
  it('rejects open, collinear, retraced and invalid paths', () => {
    expect(measureArea([a, b, c, d]).area).toBeNull()
    expect(measureArea([a, b, p(0, 2), a]).area).toBeNull()
    expect(measureArea([a, b, c, b, a])).toEqual({ area: null, ring: null, reason: 'empty' })
    expect(measureArea([a, p(0, 120), p(0, -120), a]).area).toBeNull()
    expect(measureArea([a, p(0, 180), d, a]).area).toBeNull()
  })

  it('rejects a whole great circle even with many rounded angle contributions', () => {
    const equator = Array.from({ length: 1000 }, (_, i) => p(0, (i * 360) / 1000 - 180))
    expect(measureArea([...equator, equator[0]]).reason).toBe('ambiguous')
  })

  it('rejects a crossing even when the two loops have unequal areas', () => {
    expect(measureArea([a, c, b, p(2, 0), a]).reason).toBe('crossing')
    expect(measureArea([p(0, 179), p(1, -179), p(0, -179), p(2, 179), p(0, 179)]).area).toBeNull()
  })

  it('detects a crossing caused by the curvature of an edge', () => {
    expect(measureArea([p(60, -45), p(60, 45), p(65, 0), p(70, 0), p(60, -45)]).area).toBeNull()
  })

  it('rejects touches, repeated loops and non-local overlap', () => {
    expect(measureArea([a, b, c, p(0, 0.5), d, a]).area).toBeNull()
    expect(measureArea([...box, b, c, d, a]).area).toBeNull()
    expect(measureArea([a, b, c, p(0, 0.25), p(0, 0.75), d, a]).area).toBeNull()
    expect(measureArea([...box, p(-1, -1), p(-1, 0), a]).area).toBeNull()
  })
})
