import { describe, expect, it } from 'vitest'
import {
  circlePolygon,
  clampToCircle,
  cumulativeDistancesM,
  formatRadius,
  geometryCenter,
  haversineM,
  squarePolygon,
} from './geoUtils'

describe('geo radius formatting', () => {
  it('formats radius with active unit preferences when provided', () => {
    expect(formatRadius(1609.344, { units: 'imperial', locale: 'en-US' })).toBe('1.0 mi')
    expect(formatRadius(250, { units: 'imperial', locale: 'en-US' })).toBe('820 ft')
  })
})

describe('cumulativeDistancesM', () => {
  it('adds up the distances along the line', () => {
    const [start, middle, end] = cumulativeDistancesM([
      [11, 47],
      [11, 47.001],
      [11, 47.003],
    ])
    expect(start).toBe(0)
    expect(middle).toBeCloseTo(111.2, 1)
    expect(end).toBeCloseTo(333.6, 1)
  })

  it('returns nothing for an empty line', () => {
    expect(cumulativeDistancesM([])).toEqual([])
  })
})

describe('geometryCenter', () => {
  const square = squarePolygon([10, 47], 100)

  it('does not count the corner that closes an area twice', () => {
    const center = geometryCenter(square)!
    expect(center[0]).toBeCloseTo(10, 10)
    expect(center[1]).toBeCloseTo(47, 10)
    const open = { ...square, coordinates: [square.coordinates[0].slice(0, -1)] }
    expect(geometryCenter(open)).toEqual(center)
  })

  it('ignores holes and takes every part of a divided area', () => {
    const hole = squarePolygon([10.0005, 47.0005], 10).coordinates[0]
    expect(geometryCenter({ type: 'Polygon', coordinates: [square.coordinates[0], hole] })).toEqual(
      geometryCenter(square),
    )
    const parts = [square.coordinates, squarePolygon([12, 47], 100).coordinates]
    expect(geometryCenter({ type: 'MultiPolygon', coordinates: parts })![0]).toBeCloseTo(11, 10)
  })

  it('returns a point itself and nothing for a missing or empty geometry', () => {
    expect(geometryCenter({ type: 'Point', coordinates: [10, 47, 500] })).toEqual([10, 47])
    expect(geometryCenter({ type: 'Polygon', coordinates: [] })).toBeNull()
    expect(geometryCenter(undefined)).toBeNull()
  })
})

describe('shapes around a point', () => {
  it('end where they begin', () => {
    // At the equator a rounding error is not lost in the size of the value.
    for (const { coordinates } of [circlePolygon([0, 0], 100).geometry, squarePolygon([0, 0], 100)]) {
      expect(coordinates[0].at(-1)).toEqual(coordinates[0][0])
    }
  })

  it('keeps a point inside a circle and moves one outside into it', () => {
    expect(clampToCircle([10.0001, 47], [10, 47], 100)).toEqual([10.0001, 47])
    const [lng, lat] = clampToCircle([10.1, 47], [10, 47], 100)
    expect(haversineM(47, 10, lat, lng)).toBeCloseTo(95, 0)
  })

  it('stay finite at the poles', () => {
    for (const { coordinates } of [circlePolygon([10, 90], 100).geometry, squarePolygon([10, 90], 100)]) {
      expect(coordinates[0].flat().every(value => Math.abs(value) < 180)).toBe(true)
    }
  })
})
