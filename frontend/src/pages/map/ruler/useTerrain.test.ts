import { act, cleanup, renderHook, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { apiClient } from '@/api/client'
import { MAX_VERTICES_PER_CALL } from '@/api/elevation-chunked'
import { resetAuthSession } from '@/lib/authSession'
import { EARTH_RADIUS_M } from '@/lib/geoUtils'
import { distance } from './geometry'
import { pathDistances } from './paths'
import { localGrade, terrainSamples, terrainStats } from './terrain'
import type { Leg, Point } from './types'
import { useTerrain } from './useTerrain'

vi.mock('@/api/client', async original => ({
  ...(await original<typeof import('@/api/client')>()),
  apiClient: vi.fn(),
}))

const metres = (m: number) => (m / EARTH_RADIUS_M) * (180 / Math.PI)
const p = (x: number, y = 0) => ({ lat: metres(y), lng: metres(x) })
const leg = (...path: Point[]): Leg => ({ path, length: pathDistances(path).at(-1)!, approaches: [] })
const request = vi.mocked(apiClient)
const heights = (...values: (number | null)[]) => ({ profile: values.map(elevation => ({ elevation })) })
beforeEach(() => {
  request.mockReset()
})
afterEach(cleanup)

it('samples every leg evenly, retaining the distance through bends, junctions and the return to start', () => {
  const corner = p(10)
  const bend = leg(p(0), corner, p(10, 30))
  const back = leg(p(10, 30), p(0))
  const samples = terrainSamples([bend, back])
  expect(samples).toHaveLength(5)
  expect(samples[1].distance).toBeCloseTo(20, 8)
  expect(distance(samples[1].point, corner)).toBeCloseTo(10, 8)
  expect(samples[2]).toMatchObject({ point: p(10, 30), distance: bend.length })
  expect(samples.at(-1)).toMatchObject({ point: p(0), distance: bend.length + back.length })
  const crossing = leg({ lat: 0, lng: 179.9998 }, { lat: 0, lng: -179.9998 })
  expect(Math.abs(terrainSamples([crossing])[1].point.lng)).toBeCloseTo(180, 8)
})

it('computes ascent, descent and grades on the inclusive selection without bridging missing heights', () => {
  const samples = terrainSamples([leg(p(0), p(1000))])
  expect(samples).toHaveLength(35)
  samples.forEach((s, i) => {
    s.height = i <= 17 ? 100 + (30 * i) / 17 : 130 - (20 * (i - 17)) / 17
  })
  expect(terrainStats(samples, null)).toEqual({ gain: 30, loss: 20, delta: 10, grade: expect.closeTo(1, 8) })
  expect(localGrade(samples, 0)).toBeCloseTo(6, 8)
  expect(localGrade(samples, 34)).toBeCloseTo(-4, 8)
  expect(localGrade(samples, 17)).toBeCloseTo(1, 8)
  expect(terrainStats(samples, [34, 17])).toEqual({ gain: 0, loss: 20, delta: -20, grade: expect.closeTo(-4, 8) })
  samples[17].height = null
  for (const index of [16, 17, 18]) expect(localGrade(samples, index)).toBeNull()
  expect(terrainStats(samples, null)).toEqual({ gain: null, loss: null, delta: 10, grade: expect.closeTo(1, 8) })
  expect(terrainStats(samples, [18, 34]).loss).toBeCloseTo((20 * 16) / 17, 8)
  samples[0].height = 0
  expect(terrainStats(samples, [0, 1]).gain).toBe(samples[1].height)
  expect(terrainStats(samples, [0, 0]).grade).toBeNull()
  expect(localGrade([samples[0]], 0)).toBeNull()
})

it('only queries complete, visible measurements and ignores aborted responses after edits and closing', async () => {
  const answers: ((answer: unknown) => void)[] = []
  request.mockImplementation(() => new Promise(resolve => answers.push(resolve)))
  const first = leg(p(0), p(10))
  const second = leg(p(10), p(20))
  const { result, rerender } = renderHook(
    ({ legs, enabled }: { legs: Leg[]; enabled: boolean }) => useTerrain(legs, enabled),
    {
      initialProps: { legs: [first], enabled: false },
    },
  )
  rerender({ legs: [first, { ...second, pending: true }], enabled: true })
  rerender({ legs: [first, { ...second, error: 'fallback' }], enabled: true })
  expect(request).not.toHaveBeenCalled()
  rerender({ legs: [first], enabled: true })
  rerender({ legs: [structuredClone(first)], enabled: true })
  expect(request).toHaveBeenCalledTimes(1)
  rerender({ legs: [first, second], enabled: true })
  expect(request.mock.calls[0][1]!.signal!.aborted).toBe(true)
  await act(async () => answers[1](heights(0, null, 5)))
  await act(async () => answers[0](heights(100, 200)))
  expect(result.current.samples.map(s => s.height)).toEqual([0, null, 5])
  rerender({ legs: [second], enabled: true })
  expect(result.current.samples).toEqual([])
  expect(result.current.pending).toBe(true)
  rerender({ legs: [second], enabled: false })
  expect(request.mock.calls[2][1]!.signal!.aborted).toBe(true)
  await act(async () => answers[2](heights(8, 9)))
  expect(result.current).toMatchObject({ samples: [], error: false, pending: false })
})

it('retries failed or truncated responses and keeps all-null coverage distinct from failure', async () => {
  request
    .mockRejectedValueOnce(new Error())
    .mockResolvedValueOnce(heights(0))
    .mockResolvedValueOnce(heights(null, null))
  const { result } = renderHook(() => useTerrain([leg(p(0), p(10))], true))
  await waitFor(() => expect(result.current.error).toBe(true))
  await act(async () => result.current.retry())
  expect(result.current).toMatchObject({ samples: [], error: true, pending: false })
  await act(async () => result.current.retry())
  expect(result.current).toMatchObject({ error: false, pending: false })
  expect(result.current.samples.map(s => s.height)).toEqual([null, null])
})

it('requests overlapping blocks in sequence, dropping only the repeated boundary', async () => {
  const route = leg(p(0), p(MAX_VERTICES_PER_CALL * 30 - 1))
  let finish!: (value: unknown) => void
  request
    .mockImplementationOnce(
      () =>
        new Promise(resolve => {
          finish = resolve
        }),
    )
    .mockResolvedValueOnce(heights(8, 9))
  const { result } = renderHook(() => useTerrain([route], true))
  expect(request).toHaveBeenCalledTimes(1)
  const body = (i: number) => request.mock.calls[i][1]!.body as { geometry: GeoJSON.LineString }
  expect(request.mock.calls[0][0]).toBe('/elevation/profile')
  expect(body(0)).toMatchObject({ at_vertices: true })
  expect(body(0).geometry.coordinates).toHaveLength(MAX_VERTICES_PER_CALL)
  await act(async () => finish({ profile: Array.from({ length: MAX_VERTICES_PER_CALL }, () => ({ elevation: 7 })) }))
  expect(request).toHaveBeenCalledTimes(2)
  expect(body(1).geometry.coordinates).toEqual([body(0).geometry.coordinates.at(-1), [route.path[1].lng, 0]])
  expect(result.current.samples).toHaveLength(MAX_VERTICES_PER_CALL + 1)
  expect(result.current.samples.at(-2)?.height).toBe(7)
  expect(result.current.samples.at(-1)).toMatchObject({ height: 9, distance: route.length })
})

it('distinguishes a missing elevation service from a transient failure', async () => {
  request.mockRejectedValueOnce({ status: 503, json: { code: 'feature_unavailable' } })
  const { result } = renderHook(() => useTerrain([leg(p(0), p(10))], true))
  await waitFor(() => expect(result.current.pending).toBe(false))
  expect(result.current).toMatchObject({ samples: [], error: false })
})

it('cancels the terrain request with its account session', async () => {
  let finish!: (value: unknown) => void
  request.mockImplementationOnce(
    () =>
      new Promise(resolve => {
        finish = resolve
      }),
  )
  const { result, rerender } = renderHook(() => useTerrain([leg(p(0), p(10))], true))
  act(() => resetAuthSession())
  rerender()
  expect(request).toHaveBeenCalledTimes(1)
  expect(request.mock.calls[0][1]!.signal!.aborted).toBe(true)
  await act(async () => finish(heights(8, 9)))
  expect(result.current.samples).toEqual([])
})
