import { describe, expect, it } from 'vitest'
import { EARTH_RADIUS_M } from '@/lib/geoUtils'
import { MAX_LATITUDE } from '@/lib/mapLayerArea'
import { arc, bearing, distance, interpolate, samePoint, validateLine } from './geometry'

const p = (lat: number, lng: number) => ({ lat, lng })
const origin = p(0, 0)
const degree = (Math.PI * EARTH_RADIUS_M) / 180

describe('short great-circle arcs', () => {
  it('uses the same dateline point for both spellings, without snapping close neighbours', () => {
    const east = p(40, 180)
    const west = p(40, -180)
    expect(samePoint(east, west)).toBe(true)
    expect(distance(east, west)).toBe(0)
    expect(bearing(east, west)).toBeNull()
    expect(validateLine([p(0, 170), east, west], false)).toBe('duplicate')
    expect(samePoint(east, p(40, 179.9999999999))).toBe(false)
    expect(validateLine([east, p(40, 179.9999999999)], false)).toBeNull()
  })

  it('interpolates eastwards across the dateline and rounds bearings into 0..359', () => {
    const a = p(0, 179)
    const b = p(0, -179)
    expect(distance(a, b)).toBeCloseTo(2 * degree, 7)
    expect(Math.abs(interpolate(a, b, 0.5).lng)).toBeCloseTo(180, 10)
    expect(bearing(a, b)).toBe(90)
    expect(bearing(b, a)).toBe(270)
    expect(bearing(origin, p(1, -0.001))).toBe(0)
    expect(bearing(origin, p(-1, 0))).toBe(180)
  })

  it('follows the poleward curve and preserves the exact endpoints', () => {
    const a = p(60, -45)
    const b = p(60, 45)
    const points = arc(a, b)
    expect(points[0]).toEqual(a)
    expect(points.at(-1)).toEqual(b)
    expect(Math.max(...points.map(point => point.lat))).toBeCloseTo(67.79235, 4)
    expect(bearing(a, b)).toBe(49)
    expect(distance(a, interpolate(a, b, 0.31))).toBeCloseTo(distance(a, b) * 0.31, 6)
  })

  it('keeps a unique near-antipodal arc even if its haversine rounds to one', () => {
    const a = p(45, 0)
    const b = p(-45, 179.9999999)
    expect(validateLine([a, b], false)).toBeNull()
    expect(distance(a, b)).toBeCloseTo(180 * degree - 1e-7 * degree * Math.SQRT1_2, 6)
    expect(bearing(a, b)).toBe(90)
    expect(interpolate(a, b, 0.5).lat).toBeCloseTo(0, 7)
    expect(bearing(a, p(-45, 180))).toBeNull()
  })
})

describe('measurement validation', () => {
  it('checks the full line, including an implicit return to the start', () => {
    const a = p(80, 0)
    const b = p(80, 140)
    const c = p(0, 70)
    expect(validateLine([a, c, b], false)).toBeNull()
    expect(validateLine([a, c, b], true)).toBe('outside')
    expect(validateLine([a, b, c], false)).toBe('outside')
    expect(validateLine([origin, c, p(0, 180)], true)).toBe('antipodal')
    expect(validateLine([a, c, a, c], true)).toBe('tooFew')
    expect(validateLine([a, c, origin, a], true)).toBe('duplicate')
    expect(validateLine([], false)).toBeNull()
    expect(validateLine([], true)).toBe('tooFew')
  })

  it('detects an off-centre extremum in either hemisphere without rejecting meridians', () => {
    for (const sign of [-1, 1]) {
      const a = p(sign * 85.05, 0)
      const b = p(sign * 80, 65)
      expect(Math.abs(interpolate(a, b, 0.5).lat)).toBeLessThan(MAX_LATITUDE)
      expect(validateLine([a, b], false)).toBe('outside')
      expect(validateLine([b, a], false)).toBe('outside')
      const limit = p(sign * MAX_LATITUDE, 0)
      expect(validateLine([origin, limit], false)).toBeNull()
      expect(validateLine([limit, p(limit.lat, 1e-6)], false)).toBe('outside')
    }
  })

  it('rejects invalid coordinates even for a single point', () => {
    for (const point of [p(Number.NaN, 0), p(0, Infinity), p(0, -181), p(-85.0512, 10)]) {
      expect(validateLine([point], false)).toBe('outside')
    }
  })
})
