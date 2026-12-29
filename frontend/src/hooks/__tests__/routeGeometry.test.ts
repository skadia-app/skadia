import { expect, it, vi } from 'vitest'
import type { RouteWaypoint } from '@/api/routes'
import { getElevationAtVerticesChunked } from '@/api/elevation-chunked'
import { cumulativeDistancesM } from '@/lib/geoUtils'
import { densifyLineString, drawnSegment } from '../routePlanner/geometry'
import { originalLeg } from '../routePlanner/gpxOriginal'
import { loadElevations } from '../routePlanner/legElevations'
import { withDrawnLeg } from '../routePlanner/legWork'
import { INITIAL_STATE } from '../routePlanner/state'

vi.mock('@/api/elevation-chunked', () => ({ getElevationAtVerticesChunked: vi.fn() }))

const ends: [RouteWaypoint, RouteWaypoint] = [
  { id: 'a', type: 'start', latlng: [0, 179.99] },
  { id: 'b', type: 'end', latlng: [0, -179.99] },
]

it.each([
  { smooth: false, bend: false },
  { smooth: true, bend: false },
  { smooth: true, bend: true },
])('draws and samples the short crossing (smooth $smooth, bend $bend)', async ({ smooth, bend }) => {
  const coordinates = ends.map(({ latlng: [lat, lng] }) => [lng, lat])
  const profile = cumulativeDistancesM(coordinates).map(dist_m => ({ dist_m, ele_m: null }))
  const original = originalLeg('a', 'b', coordinates, profile)
  const before = structuredClone(original)
  const state = { ...INITIAL_STATE, waypoints: ends, segments: [original] }
  const [segment] = withDrawnLeg(state, ends, bend ? [[0.001, -179.998]] : [], { smooth }).segments
  expect(segment.gpx_original).toBeUndefined()
  expect(segment.distance_m).toBeGreaterThan(2200)
  expect(segment.distance_m).toBeLessThan(2300)
  vi.mocked(getElevationAtVerticesChunked).mockImplementationOnce(async line =>
    cumulativeDistancesM(line.coordinates).map(dist_m => ({ dist_m, ele_m: 10 })),
  )
  const sampled = await loadElevations(segment, null, new AbortController().signal)
  const coords = sampled.geometry!.coordinates
  expect(coords.length).toBeLessThan(140)
  expect(coords.every(([lng]) => Math.abs(lng) >= 179.99 && Math.abs(lng) <= 180)).toBe(true)
  expect(coords[0]).toEqual([179.99, 0])
  expect(coords.at(-1)).toEqual([-179.99, 0])
  const axis = cumulativeDistancesM(coords)
  expect(axis.every((dist, i) => !i || (dist > axis[i - 1] && dist - axis[i - 1] <= 25.001))).toBe(true)
  expect(sampled.elevation_profile?.at(-1)?.dist_m).toBeCloseTo(segment.distance_m, 3)
  expect(original).toEqual(before)
})

it('counts all edges and preserves the exact original vertices at the sampling limit', () => {
  const line: GeoJSON.LineString = {
    type: 'LineString',
    coordinates: [
      [-179.99, 0, 5],
      [179.99, 0, 6],
      [179.97, 0, 7],
    ],
  }
  expect(densifyLineString(line, 1200, 4)).toBeNull()
  const dense = densifyLineString(line, 1200, 5)!.coordinates
  expect(dense).toHaveLength(5)
  expect(dense.filter((_, i) => i % 2 === 0)).toEqual(line.coordinates)
  expect(Math.abs(dense[1][0])).toBeCloseTo(180)
})

it('reports an unavailable profile instead of thinning an oversized drawing or retaining old heights', async () => {
  const segment = drawnSegment(ends, [[0, 170]], {
    smooth: false,
    elevation_gain: 15,
    elevation_profile: [{ dist_m: 0, ele_m: 11 }],
  })
  const toast = vi.fn()
  vi.mocked(getElevationAtVerticesChunked).mockClear()
  const loaded = await loadElevations(segment, toast, new AbortController().signal)
  expect(getElevationAtVerticesChunked).not.toHaveBeenCalled()
  expect(toast).toHaveBeenCalledOnce()
  expect(loaded.geometry).toBe(segment.geometry)
  expect(loaded.elevation_profile).toBeNull()
  expect(loaded.elevation_gain).toBe(0)
})
