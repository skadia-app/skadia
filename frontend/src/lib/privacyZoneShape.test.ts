import { describe, expect, it } from 'vitest'
import { circlePolygon } from './geoUtils'
import { crossesItself, privacyZoneCorners, privacyZoneShape } from './privacyZoneShape'

const ring = [
  [20, 10],
  [22, 10],
  [22, 12],
  [20, 12],
  [20, 10],
]
const circle = { zone_type: 'circle', lat: 10, lng: 20, radius_m: 300 } as const
const polygon = {
  ...circle,
  zone_type: 'polygon',
  polygon: JSON.stringify({ type: 'Polygon', coordinates: [ring] }),
} as const

describe('privacyZoneShape', () => {
  it('uses the radius for circles and the outline for polygons, wherever their point is', () => {
    expect(privacyZoneShape(circle)).toEqual(circlePolygon([20, 10], 300, 32).geometry)
    expect(privacyZoneShape({ ...polygon, lat: 11.9, lng: 21.9 }).coordinates).toEqual([ring])
    expect(privacyZoneCorners(polygon)).toEqual(ring.slice(0, -1))
    expect(privacyZoneCorners(circle)).toEqual([])
  })

  it('falls back to the radius for an unreadable outline', () => {
    expect(privacyZoneShape({ ...polygon, polygon: '{' })).toEqual(circlePolygon([20, 10], 300, 32).geometry)
    expect(privacyZoneCorners({ ...polygon, polygon: '{' })).toEqual([])
  })
})

describe('crossesItself', () => {
  it('finds a bow tie, but not a concave or unfinished outline', () => {
    expect(
      crossesItself([
        [0, 0],
        [2, 2],
        [2, 0],
        [0, 2],
      ]),
    ).toBe(true)
    expect(
      crossesItself([
        [0, 0],
        [2, 0],
        [2, 1],
        [1, 1],
        [1, 2],
        [0, 2],
      ]),
    ).toBe(false)
    expect(crossesItself([])).toBe(false)
  })
})
