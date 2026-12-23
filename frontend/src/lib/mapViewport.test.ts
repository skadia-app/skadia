import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { resetAuthSession } from '@/lib/authSession'
import {
  beginViewportSession,
  createViewportWriter,
  lastCamera,
  loadViewport,
  shownArea,
  type StoredViewport,
} from './mapViewport'

const api = vi.hoisted(() => vi.fn())
vi.mock('@/api/client', () => ({ apiClient: api }))
vi.mock('@/lib/queryClient', () => ({ clearQueryClientCache: vi.fn() }))

const viewport: StoredViewport = { center: [10, 50], zoom: 8.2, viewMode: 'tracks', baseStyle: 'osm' }
function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>(done => {
    resolve = done
  })
  return { promise, resolve }
}
const puts = () => api.mock.calls.filter(([, options]) => options?.method === 'PUT')

describe('account viewport', () => {
  beforeEach(() => {
    resetAuthSession()
    vi.useFakeTimers()
    api.mockReset().mockResolvedValue(null)
    localStorage.clear()
  })
  afterEach(() => {
    resetAuthSession()
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('hydrates only from the account endpoint and removes, but never reads, a legacy position', async () => {
    localStorage.setItem('skadia-map-viewport', JSON.stringify({ ...viewport, center: [80, 20] }))
    const readStorage = vi.spyOn(Storage.prototype, 'getItem')
    api.mockResolvedValueOnce(viewport)
    await beginViewportSession('account').ready
    expect(readStorage).not.toHaveBeenCalled()
    expect(localStorage.length).toBe(0)
    expect(api).toHaveBeenCalledWith('/settings/map-viewport', expect.objectContaining({ cache: 'no-store' }))
    expect(loadViewport()).toEqual(viewport)
    const snapshot = loadViewport()!
    snapshot.center[0] = 90
    expect(loadViewport()?.center).toEqual(viewport.center)
    expect(puts()).toHaveLength(0)
  })

  it('debounces current camera and preference choices without browser persistence', async () => {
    await beginViewportSession('account').ready
    const writeStorage = vi.spyOn(Storage.prototype, 'setItem')
    const save = createViewportWriter()
    save(viewport)
    const latest: StoredViewport = { ...viewport, center: [370, 50], zoom: 0, viewMode: 'off', baseStyle: 'my:layer' }
    save(latest)
    expect(loadViewport()).toEqual(latest)
    await vi.advanceTimersByTimeAsync(499)
    expect(puts()).toHaveLength(0)
    await vi.advanceTimersByTimeAsync(1)
    expect(puts()).toHaveLength(1)
    expect(puts()[0]?.[1]).toMatchObject({ body: latest, cache: 'no-store' })
    expect(writeStorage).not.toHaveBeenCalled()
  })

  it('serializes writes and never replaces a newer camera with an older response', async () => {
    await beginViewportSession('account').ready
    const first = deferred<StoredViewport>()
    api.mockImplementation((_path, options) => (options?.method === 'PUT' ? first.promise : Promise.resolve(null)))
    const save = createViewportWriter()
    save(viewport)
    await vi.advanceTimersByTimeAsync(500)
    const newer = { ...viewport, zoom: 9.5 }
    save(newer)
    await vi.advanceTimersByTimeAsync(500)
    expect(puts()).toHaveLength(1)
    first.resolve(viewport)
    await vi.advanceTimersByTimeAsync(500)
    expect(puts()).toHaveLength(2)
    expect(puts()[1]?.[1]?.body).toEqual(newer)
    expect(loadViewport()).toEqual(newer)
  })

  it('clears queued saves on a cross-tab auth reset and rejects old callbacks and a late GET', async () => {
    const old = deferred<StoredViewport>()
    api.mockReturnValueOnce(old.promise)
    const first = beginViewportSession('account')
    const oldWriter = createViewportWriter()
    oldWriter(viewport)
    // BroadcastChannel token changes and logout both reset this shared session.
    resetAuthSession()
    expect(loadViewport()).toBeNull()
    const other = { ...viewport, center: [-20, 40] as [number, number], baseStyle: 'other' }
    api.mockResolvedValueOnce(other)
    await beginViewportSession('account').ready
    old.resolve(viewport)
    await first.ready
    first.close()
    oldWriter(viewport)
    await vi.advanceTimersByTimeAsync(1000)
    expect(loadViewport()).toEqual(other)
    expect(puts()).toHaveLength(0)
  })

  it('aborts an in-flight PUT and ignores its late success after an account switch', async () => {
    await beginViewportSession('account').ready
    const old = deferred<StoredViewport>()
    api.mockReturnValueOnce(old.promise)
    createViewportWriter()(viewport)
    await vi.advanceTimersByTimeAsync(500)
    const signal = puts()[0]?.[1]?.signal
    resetAuthSession()
    expect(signal?.aborted).toBe(true)
    await beginViewportSession('account').ready
    old.resolve(viewport)
    await vi.advanceTimersByTimeAsync(1000)
    expect(loadViewport()).toBeNull()
    expect(puts()).toHaveLength(1)
  })

  it('does not replace a more recent local interaction with a delayed initial GET', async () => {
    const get = deferred<StoredViewport>()
    api.mockReturnValueOnce(get.promise)
    const session = beginViewportSession('account')
    const latest = { ...viewport, zoom: 5 }
    createViewportWriter()(latest)
    get.resolve(viewport)
    await session.ready
    expect(loadViewport()).toEqual(latest)
  })

  it('loads the saved account selection again after a new session', async () => {
    let server: StoredViewport | null = null
    api.mockImplementation((_path, options) => {
      if (options?.method === 'PUT') server = options.body as StoredViewport
      return Promise.resolve(server)
    })
    const first = beginViewportSession('account')
    await first.ready
    createViewportWriter()(viewport)
    await vi.advanceTimersByTimeAsync(500)
    first.close()
    resetAuthSession()
    expect(loadViewport()).toBeNull()
    await beginViewportSession('account').ready
    expect(loadViewport()).toEqual(viewport)
  })

  it('uses defaults on read failure and retries a failed save only on another interaction', async () => {
    api.mockRejectedValueOnce(new TypeError('offline'))
    await beginViewportSession('account').ready
    expect(loadViewport()).toBeNull()
    api.mockRejectedValueOnce(new TypeError('offline'))
    const save = createViewportWriter()
    save(viewport)
    await vi.advanceTimersByTimeAsync(500)
    await vi.advanceTimersByTimeAsync(10000)
    expect(puts()).toHaveLength(1)
    expect(loadViewport()).toEqual(viewport)
    save({ ...viewport, zoom: 10 })
    await vi.advanceTimersByTimeAsync(500)
    expect(puts()).toHaveLength(2)
  })

  it('opens the gate at the deadline even if a transport ignores abort, then ignores its late value', async () => {
    const late = deferred<StoredViewport>()
    api.mockReturnValueOnce(late.promise)
    const session = beginViewportSession('account')
    await vi.advanceTimersByTimeAsync(5000)
    await session.ready
    expect(loadViewport()).toBeNull()
    late.resolve(viewport)
    await Promise.resolve()
    expect(loadViewport()).toBeNull()
  })

  it('bounds preference loading and still works with disabled browser storage', async () => {
    vi.spyOn(Storage.prototype, 'removeItem').mockImplementation(() => {
      throw new DOMException('blocked')
    })
    api.mockImplementationOnce(
      (_path, options) =>
        new Promise((_resolve, reject) => {
          options?.signal?.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')))
        }),
    )
    const session = beginViewportSession('account')
    await vi.advanceTimersByTimeAsync(5000)
    await session.ready
    expect(loadViewport()).toBeNull()
  })

  it.each([
    null,
    {},
    { ...viewport, zoom: -1 },
    { ...viewport, zoom: 25 },
    { ...viewport, center: [10, 91] },
    { ...viewport, viewMode: 'unknown' },
    { ...viewport, baseStyle: '' },
    { ...viewport, baseStyle: 'x\n' },
  ])('ignores unusable server data (%j)', async value => {
    api.mockResolvedValueOnce(value)
    await beginViewportSession('account').ready
    expect(loadViewport()).toBeNull()
  })

  it('gives the section the main map showed last, as large as the window', async () => {
    vi.stubGlobal('innerWidth', 1024)
    vi.stubGlobal('innerHeight', 512)
    const round = () => shownArea().map(side => Math.round(side * 10) / 10)
    // Without a stored one it is the first view of a new map.
    expect(lastCamera().zoom).toBe(6)
    expect(shownArea()[0]).toBeLessThan(10.45)
    api.mockResolvedValueOnce({ ...viewport, center: [40, 0], zoom: 2 })
    await beginViewportSession('account').ready
    // The world is 2048 pixels wide at this zoom level.
    expect(round()).toEqual([-50, -41, 130, 41])
    const save = createViewportWriter()
    save({ ...viewport, center: [400, 0], zoom: 2 })
    expect(round()).toEqual([-50, -41, 130, 41])
    save({ ...viewport, center: [170, 0], zoom: 2 })
    expect(round()).toEqual([80, -41, 180, 41])
    vi.unstubAllGlobals()
  })
})
