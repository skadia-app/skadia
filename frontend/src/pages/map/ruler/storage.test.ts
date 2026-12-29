import { act, renderHook } from '@testing-library/react'
import { afterEach, beforeAll, beforeEach, expect, it, vi } from 'vitest'
import { clearToken, getToken, initAuthSync, setToken } from '@/lib/auth'
import { updateMeasurementAccount } from '@/lib/measurementSession'
import { authSession } from '@/lib/authSession'
import { readMeasurement, useMeasurementRevision, writeMeasurement } from './storage'
import type { Measurement } from './types'

const user = 'ruler-owner'
const token = (sub = user, iat = 1) => `h.${btoa(JSON.stringify({ sub, iat }))}.s`
const point = { lat: 1.234567890123, lng: -2.5 }
const sample: Measurement = {
  points: [point, { lat: 1, lng: -2 }, { lat: 2, lng: -2 }],
  closed: true,
  mode: 'air',
  profile: null,
  elevation: true,
}
const empty: Measurement = { points: [], closed: false, mode: 'air', profile: null, elevation: false }
let receive: (data: unknown) => void

beforeAll(() => {
  window.history.replaceState(null, '', '/licenses')
  vi.stubGlobal(
    'BroadcastChannel',
    class {
      postMessage() {}
      set onmessage(handler: (event: { data: unknown }) => void) {
        receive = data => handler({ data })
      }
    },
  )
  initAuthSync()
  vi.unstubAllGlobals()
})

beforeEach(() => {
  localStorage.clear()
  sessionStorage.clear()
  setToken(token())
})

afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  clearToken()
})

it('only stores confirmed coordinates and options in this tab, and erases the entire copy on clear', () => {
  const withPreview = {
    ...sample,
    points: [{ ...point, preview: true }, ...sample.points.slice(1)],
    history: [empty],
    terrain: [10],
  }
  expect(writeMeasurement(user, withPreview)).toBe(true)
  expect(readMeasurement(user)).toEqual(sample)
  expect(sessionStorage.length).toBe(1)
  expect(JSON.parse(sessionStorage.getItem(sessionStorage.key(0)!)!)).toEqual({ version: 1, measurement: sample })
  expect(localStorage.length).toBe(1)
  expect(localStorage.getItem(localStorage.key(0)!)).toMatch(/^\d+(-\d+){3}$/)
  expect(writeMeasurement(user, empty)).toBe(true)
  expect(sessionStorage.length).toBe(0)
  expect(readMeasurement(user)).toBeNull()
})

it('restores a full profile after a reload and the first confirmation via cookie, then survives rotation', async () => {
  const config = {
    name: 'Walk',
    profile: 'hiking',
    uphill_cost: 0,
    turn_cost: 165,
    allow_steps: false,
    snap_threshold_m: 25,
    track_grade4_cost: 3.75,
    allow_unscaled_via_ferrata: true,
    sport_types: ['running'],
    predicates: [{ sport: 'running', sub_type: 'trail' }],
    modifier_filters: { is_electric: false },
  }
  const measurement: Measurement = { ...sample, mode: 'ways', profile: { engine: 'badrouter', config } }
  expect(writeMeasurement(user, measurement)).toBe(true)
  vi.resetModules()
  const restored = await import('@/lib/auth')
  const storage = await import('./storage')
  vi.spyOn(globalThis, 'fetch')
    .mockResolvedValueOnce(Response.json({ token: token(user, 2) }))
    .mockResolvedValueOnce(Response.json({ token: token(user, 3) }))
  expect(await restored.tryRestoreSession()).toBe(true)
  expect(storage.readMeasurement(user)).toEqual(measurement)
  expect(await restored.refreshToken()).toBe(true)
  expect(storage.readMeasurement(user)).toEqual(measurement)
})

it('keeps the previous service choice while measuring by air and accepts a lone start', () => {
  const measurement: Measurement = { ...empty, points: [point], profile: { engine: 'brouter', name: 'retired' } }
  expect(writeMeasurement(user, measurement)).toBe(true)
  receive({ type: 'token-update', token: token(user, 2) })
  expect(readMeasurement(user)).toEqual(measurement)
})

it('rejects malformed, unknown and inconsistent snapshots before starting any route', () => {
  expect(writeMeasurement(user, sample)).toBe(true)
  const key = sessionStorage.key(0)!
  const encode = (patch: object) => JSON.stringify({ version: 1, measurement: { ...sample, ...patch } })
  for (const raw of [
    '{',
    'null',
    JSON.stringify({ version: 2, measurement: sample }),
    encode({ points: [point] }),
    encode({ points: [point, point, null] }),
    encode({ points: [{ lat: 95, lng: 0 }], closed: false }),
    encode({
      points: [
        { lat: 80, lng: 0 },
        { lat: 80, lng: 140 },
      ],
      closed: false,
    }),
    encode({ mode: 'ways' }),
    encode({ mode: 'unknown' }),
    encode({ elevation: 'false' }),
    encode({ profile: { engine: 'brouter', name: '' } }),
    encode({ profile: { engine: 'badrouter', config: { profile: 'hiking', allow_steps: 0 } } }),
    encode({ profile: { engine: 'badrouter', config: { profile: 'hiking', history: [] } } }),
  ]) {
    sessionStorage.setItem(key, raw)
    expect(readMeasurement(user)).toBeNull()
  }
})

it('discards the previous account outside the map and refuses late writes or clears from it', () => {
  sessionStorage.setItem('other', 'keep')
  expect(writeMeasurement(user, sample)).toBe(true)
  expect(readMeasurement('other')).toBeNull()
  setToken(token('other'))
  expect(sessionStorage.length).toBe(1)
  expect(writeMeasurement('other', sample)).toBe(true)
  expect(writeMeasurement(user, sample)).toBe(false)
  expect(writeMeasurement(user, empty)).toBe(false)
  expect(readMeasurement('other')).toEqual(sample)
  receive({ type: 'token-update', token: token(user, 2) })
  expect(readMeasurement(user)).toBeNull()
  expect(sessionStorage.getItem('other')).toBe('keep')
})

it.each(['local', 'broadcast'])(
  'drops the tab copy on %s logout outside the map before the same account signs back in',
  origin => {
    expect(writeMeasurement(user, sample)).toBe(true)
    if (origin === 'local') clearToken()
    else receive({ type: 'logout' })
    expect(sessionStorage.length).toBe(0)
    expect(writeMeasurement(user, sample)).toBe(false)
    setToken(token(user, 2))
    expect(readMeasurement(user)).toBeNull()
  },
)

it.each(['storage', 'pageshow', 'token-update'])(
  'expires a mounted measurement on %s after a missed logout, without changing authentication',
  event => {
    expect(writeMeasurement(user, sample)).toBe(true)
    const { result, unmount } = renderHook(useMeasurementRevision)
    const before = result.current
    const session = authSession
    const key = localStorage.key(0)!
    localStorage.setItem(key, 'another-generation')
    act(() => {
      if (event === 'token-update') receive({ type: event, token: token(user, 2) })
      else if (event === 'storage') window.dispatchEvent(new StorageEvent('storage', { key }))
      else window.dispatchEvent(new Event('pageshow'))
    })
    expect(authSession).toBe(session)
    expect(getToken()).toBe(token(user, event === 'token-update' ? 2 : 1))
    expect(result.current).toBeGreaterThan(before)
    expect(sessionStorage.length).toBe(0)
    expect(readMeasurement(user)).toBeNull()
    unmount()
  },
)

it('ignores a stale tab snapshot after a logout elsewhere while this page was unloaded', async () => {
  expect(writeMeasurement(user, sample)).toBe(true)
  const key = sessionStorage.key(0)!
  const raw = sessionStorage.getItem(key)!
  clearToken()
  setToken(token())
  sessionStorage.setItem(key, raw)
  vi.resetModules()
  const restored = await import('@/lib/auth')
  vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(Response.json({ token: token(user, 2) }))
  expect(await restored.tryRestoreSession()).toBe(true)
  expect((await import('./storage')).readMeasurement(user)).toBeNull()
  expect(sessionStorage.length).toBe(0)
})

it.each(['sessionStorage', 'localStorage'])(
  'keeps auth functional and reports failed persistence with blocked %s',
  storage => {
    vi.stubGlobal(storage, undefined)
    expect(writeMeasurement(user, sample)).toBe(false)
    expect(readMeasurement(user)).toBeNull()
    clearToken()
    setToken(token('other'))
    expect(getToken()).toBe(token('other'))
  },
)

it('refuses to re-save stale state before a suspended tab receives any events', () => {
  expect(writeMeasurement(user, sample)).toBe(true)
  localStorage.removeItem(localStorage.key(0)!)
  expect(writeMeasurement(user, { ...sample, closed: false })).toBe(false)
  expect(readMeasurement(user)).toBeNull()
  expect(sessionStorage.length).toBe(0)
})

it('does not restore an outdated copy after a quota failure', () => {
  expect(writeMeasurement(user, sample)).toBe(true)
  vi.spyOn(Storage.prototype, 'setItem').mockImplementationOnce(() => {
    throw new DOMException('', 'QuotaExceededError')
  })
  expect(writeMeasurement(user, { ...sample, closed: false })).toBe(false)
  expect(readMeasurement(user)).toBeNull()
})

it('does not rotate shared state when two restored tabs take their first measurement', async () => {
  localStorage.clear()
  updateMeasurementAccount(user, false)
  const firstTab = sessionStorage
  vi.resetModules()
  const second = await import('./storage')
  const secondTab = new Map<string, string>()
  const sharedWrite = vi.spyOn(Storage.prototype, 'setItem')
  const { result, unmount } = renderHook(useMeasurementRevision)
  const before = result.current
  expect(writeMeasurement(user, sample)).toBe(true)
  vi.stubGlobal('sessionStorage', {
    get length() {
      return secondTab.size
    },
    key: (i: number) => Array.from(secondTab.keys())[i],
    setItem: (key: string, value: string) => secondTab.set(key, value),
    getItem: (key: string) => secondTab.get(key),
    removeItem: (key: string) => secondTab.delete(key),
  })
  const other = { ...sample, closed: false }
  expect(second.writeMeasurement(user, other)).toBe(true)
  expect(second.readMeasurement(user)).toEqual(other)
  expect(sharedWrite.mock.contexts).not.toContain(localStorage)
  vi.stubGlobal('sessionStorage', firstTab)
  act(() => window.dispatchEvent(new Event('pageshow')))
  expect(result.current).toBe(before)
  expect(readMeasurement(user)).toEqual(sample)
  unmount()
})

it('never reuses a missing generation when shared storage is full across sign-ins', async () => {
  localStorage.clear()
  const write = Storage.prototype.setItem
  vi.spyOn(Storage.prototype, 'setItem').mockImplementation(function (this: Storage, key, value) {
    if (this === localStorage) throw new DOMException('', 'QuotaExceededError')
    write.call(this, key, value)
  })
  updateMeasurementAccount(user, false)
  expect(writeMeasurement(user, sample)).toBe(false)
  clearToken()
  setToken(token())
  sessionStorage.setItem(`skadia-map-ruler:initial:${user}`, JSON.stringify({ version: 1, measurement: sample }))
  vi.resetModules()
  const restored = await import('./storage')
  expect(restored.readMeasurement(user)).toBeNull()
  expect(restored.writeMeasurement(user, sample)).toBe(false)
})
