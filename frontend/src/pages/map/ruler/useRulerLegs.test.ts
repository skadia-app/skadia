import { act, cleanup, renderHook } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { apiClient } from '@/api/client'
import { resetAuthSession } from '@/lib/authSession'
import { distance } from './geometry'
import { routeLeg } from './paths'
import type { Measurement, Point, WayProfile } from './types'
import { useRulerLegs } from './useRulerLegs'

vi.mock('@/api/client', async original => ({
  ...(await original<typeof import('@/api/client')>()),
  apiClient: vi.fn(),
}))

const a = { lat: 1, lng: 2 }
const b = { lat: 2, lng: 3 }
const c = { lat: 3, lng: 4 }
const d = { lat: 4, lng: 5 }
const profile: WayProfile = { engine: 'badrouter', config: { profile: 'hiking', uphill_cost: 5 } }
const ways: Measurement = { points: [a, b, c], profile, closed: false, mode: 'ways', elevation: false }
const coords = (points: Point[]) => points.map(p => [p.lng, p.lat])
const line = (points: Point[], properties = {}) => ({
  type: 'FeatureCollection',
  features: [{ type: 'Feature', properties, geometry: { type: 'LineString', coordinates: coords(points) } }],
})

const request = vi.mocked(apiClient)
const answers: ((response: unknown) => void)[] = []
const signal = (i: number) => request.mock.calls[i][1]!.signal!
beforeEach(() => {
  answers.length = 0
  request.mockReset().mockImplementation(() => new Promise(resolve => answers.push(resolve)))
})
afterEach(cleanup)

it('keeps air and unavailable ways local, including the return leg', () => {
  const { result, rerender } = renderHook((m: Measurement) => useRulerLegs(m, false), { initialProps: ways })
  expect(result.current.legs.map(l => l.error)).toEqual(['unavailable', 'unavailable'])
  rerender({ ...ways, mode: 'air', closed: true })
  expect(result.current.legs.map(l => l.length)).toEqual([distance(a, b), distance(b, c), distance(c, a)])
  expect(request).not.toHaveBeenCalled()
})

it('limits requests to two, preserves unchanged work across edits and retries only gaps', async () => {
  const closed = { ...ways, closed: true }
  const { result, rerender } = renderHook((m: Measurement) => useRulerLegs(m, true), { initialProps: closed })
  expect(request).toHaveBeenCalledTimes(2)
  expect(request).toHaveBeenNthCalledWith(
    1,
    '/routing/route-internal',
    expect.objectContaining({
      body: { from: [1, 2], to: [2, 3], config: profile.config },
    }),
  )
  expect(result.current.legs.every(l => l.pending)).toBe(true)
  await act(async () => answers[1](line([b, c])))
  expect(request).toHaveBeenCalledTimes(3)
  expect(request.mock.calls[2][1]!.body).toMatchObject({ from: [3, 4], to: [1, 2] })
  rerender({ ...closed, points: [a, d, b, c] })
  expect(signal(0).aborted).toBe(true)
  expect(signal(2).aborted).toBe(false)
  expect(request).toHaveBeenCalledTimes(4)
  expect(result.current.legs[2].length).toBe(distance(b, c))
  await act(async () => answers[2](line([c, a])))
  expect(request).toHaveBeenCalledTimes(5)
  await act(async () => {
    answers[3](line([a, d], { fallback: true }))
    answers[4]({ status: 'no_data' })
  })
  expect(result.current.legs.map(l => l.error)).toEqual(['fallback', 'no_data', undefined, undefined])
  act(() => result.current.retry())
  expect(request).toHaveBeenCalledTimes(7)
  await act(async () => {
    answers[5](line([a, d]))
    answers[6](line([d, b]))
  })
  expect(result.current.legs.map(l => l.path)).toEqual([
    [a, d],
    [d, b],
    [b, c],
    [c, a],
  ])
  rerender({ ...closed, points: [a, d, b, c], elevation: true, profile: structuredClone(profile) })
  expect(request).toHaveBeenCalledTimes(7)
})

it('ignores a late result even after restoring the same points and profile', async () => {
  const original = { ...ways, points: [a, b] }
  const { result, rerender, unmount } = renderHook((m: Measurement) => useRulerLegs(m, true), {
    initialProps: original,
  })
  rerender({ ...original, profile: { engine: 'badrouter', config: { ...profile.config, uphill_cost: 6 } } })
  expect(signal(0).aborted).toBe(true)
  rerender(original)
  expect(signal(1).aborted).toBe(true)
  await act(async () => answers[2](line([a, c, b])))
  await act(async () => answers[0](line([a, b])))
  expect(result.current.legs[0].path).toEqual([a, c, b])
  rerender({ ...original, points: [b, a], profile: { engine: 'brouter', name: 'hiking-mountain' } })
  expect(result.current.legs[0].pending).toBe(true)
  expect(request).toHaveBeenLastCalledWith(
    '/routing/route',
    expect.objectContaining({
      body: {
        waypoints: [
          [2, 3],
          [1, 2],
        ],
        profile: 'hiking-mountain',
      },
    }),
  )
  unmount()
  expect(signal(3).aborted).toBe(true)
})

it('counts and marks supplied, embedded and implicit approaches only once, ignoring router distances', async () => {
  const mid = { lat: 2, lng: 2 }
  const properties = {
    distance_m: 2,
    total_distance_m: 3,
    elevation_profile: [{ dist_m: 4, ele_m: 0 }],
    approach_from: coords([a, mid, b]),
    approach_to: coords([c, d]),
  }
  for (const points of [
    [b, b, c],
    [a, mid, b, c, d],
  ]) {
    request.mockResolvedValueOnce(line(points, properties))
    const leg = await routeLeg(a, d, profile, new AbortController().signal)
    expect(leg.path).toEqual([a, mid, b, c, d])
    expect(leg.approaches).toEqual([
      [a, mid, b],
      [c, d],
    ])
    expect(leg.length).toBe(distance(a, mid) + distance(mid, b) + distance(b, c) + distance(c, d))
  }
  request.mockResolvedValueOnce(line([b, c]))
  const leg = await routeLeg(a, d, profile, new AbortController().signal)
  expect(leg.path).toEqual([a, b, c, d])
  expect(leg.approaches).toEqual([
    [a, b],
    [c, d],
  ])
})

it('rejects unusable geometry and distinguishes service failures', async () => {
  request
    .mockResolvedValueOnce(
      line([
        { lat: 80, lng: 0 },
        { lat: 80, lng: 140 },
      ]),
    )
    .mockResolvedValueOnce(line([a, a]))
    .mockRejectedValueOnce({ status: 503, json: { code: 'feature_unavailable' } })
    .mockRejectedValueOnce(new Error())
  for (const error of ['outside', 'error', 'unavailable', 'error']) {
    const leg = await routeLeg(a, b, profile, new AbortController().signal)
    expect(leg).toMatchObject({ error, length: 0 })
  }
})

it('aborts both running legs on session reset before any queued work can start', async () => {
  const { rerender } = renderHook(() => useRulerLegs({ ...ways, closed: true }, true))
  act(() => resetAuthSession())
  rerender()
  expect(signal(0).aborted).toBe(true)
  expect(signal(1).aborted).toBe(true)
  await act(async () => answers[0](line([a, b])))
  expect(request).toHaveBeenCalledTimes(2)
})

it('waits for the saved profile catalog before marking a service unavailable', () => {
  const { result, rerender } = renderHook((loading: boolean) => useRulerLegs(ways, false, loading), {
    initialProps: true,
  })
  expect(result.current.legs.every(leg => leg.pending && !leg.error)).toBe(true)
  rerender(false)
  expect(result.current.legs.every(leg => leg.error === 'unavailable')).toBe(true)
  expect(request).not.toHaveBeenCalled()
})
