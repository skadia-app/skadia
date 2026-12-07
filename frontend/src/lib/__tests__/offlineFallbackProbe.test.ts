import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { MapLayer } from '@/api/mapLayers'
import {
  consumeOfflineFallbackToast,
  EXTERNAL_BASE_PROBE_TIMEOUT_MS,
  EXTERNAL_BASE_RECHECK_INTERVAL_MS,
  EXTERNAL_BASE_REPROBE_INTERVAL_MS,
  EXTERNAL_BASE_REPROBE_MIN_GAP_MS,
  getExternalBaseProbeStatus,
  isExpectedProbeContentType,
  isExternalBaseLayer,
  probeExternalBaseLayer,
  resetOfflineFallbackProbeForTests,
  resolveExternalProbeTarget,
  retryExternalBaseProbe,
  subscribeExternalBaseProbe,
  watchExternalBaseHost,
} from '@/lib/offlineFallbackProbe'

function makeLayer(overrides: Partial<MapLayer> = {}): MapLayer {
  return {
    id: 1,
    key: 'osm',
    role: 'base',
    name: 'OSM',
    source_kind: 'raster_tiles',
    url_template: 'https://{switch:a,b,c}.tile.example.test/{z}/{x}/{y}.png',
    attribution: 'Test',
    default_opacity: 100,
    is_system: true,
    enabled: true,
    sort_order: 1,
    proxy_through_backend: false,
    created_at: '',
    updated_at: '',
    ...overrides,
  }
}

describe('offlineFallbackProbe', () => {
  beforeEach(() => {
    resetOfflineFallbackProbeForTests()
    vi.restoreAllMocks()
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })

  it('resolves raster and vector probe targets and excludes same-origin/offline layers', () => {
    const raster = makeLayer()
    expect(resolveExternalProbeTarget(raster, 'https://skadia.example')).toEqual({
      url: 'https://a.tile.example.test/0/0/0.png',
      origin: 'https://a.tile.example.test',
      kind: 'raster',
    })

    const vector = makeLayer({
      key: 'dark',
      source_kind: 'vector_style',
      url_template: undefined,
      style_url: 'https://tiles.example.test/styles/dark',
    })
    expect(resolveExternalProbeTarget(vector, 'https://skadia.example')).toEqual({
      url: 'https://tiles.example.test/styles/dark',
      origin: 'https://tiles.example.test',
      kind: 'vector',
    })

    const wmsLayer = makeLayer({
      url_template: 'https://wms.example.test/service?bbox={bbox-epsg-3857}',
    })
    expect(resolveExternalProbeTarget(wmsLayer, 'https://skadia.example')).toBeNull()

    const quadkeyLayer = makeLayer({
      url_template: 'https://tiles.example.test/{quadkey}.png',
    })
    expect(resolveExternalProbeTarget(quadkeyLayer, 'https://skadia.example')).toBeNull()

    const offline = makeLayer({
      key: 'offline',
      source_kind: 'protomaps_offline',
      url_template: undefined,
    })
    expect(resolveExternalProbeTarget(offline, 'https://skadia.example')).toBeNull()
    expect(isExternalBaseLayer(offline, 'https://skadia.example')).toBe(false)

    const sameOriginRaster = makeLayer({
      url_template: 'https://skadia.example/local-tiles/{z}/{x}/{y}.png',
    })
    expect(resolveExternalProbeTarget(sameOriginRaster, 'https://skadia.example')).toBeNull()
  })

  it('validates content types strictly and rejects captive-portal HTML', () => {
    expect(isExpectedProbeContentType('raster', 'image/png')).toBe(true)
    expect(isExpectedProbeContentType('raster', 'image/jpeg; charset=binary')).toBe(true)
    expect(isExpectedProbeContentType('raster', 'text/html; charset=utf-8')).toBe(false)
    expect(isExpectedProbeContentType('raster', null)).toBe(false)

    expect(isExpectedProbeContentType('vector', 'application/json')).toBe(true)
    expect(isExpectedProbeContentType('vector', 'application/vnd.mapbox+json; charset=utf-8')).toBe(true)
    expect(isExpectedProbeContentType('vector', 'text/html')).toBe(false)
  })

  it('marks reachable on 2xx with matching content type and shares a single probe per session', async () => {
    const fetchMock = vi.fn(async () => new Response('', { status: 200, headers: { 'content-type': 'image/png' } }))
    vi.stubGlobal('fetch', fetchMock)

    const layer = makeLayer()
    const [r1, r2] = await Promise.all([
      probeExternalBaseLayer(layer, 'https://skadia.example'),
      probeExternalBaseLayer(layer, 'https://skadia.example'),
    ])

    expect(r1).toBe('reachable')
    expect(r2).toBe('reachable')
    expect(getExternalBaseProbeStatus('https://a.tile.example.test')).toBe('reachable')
    expect(fetchMock).toHaveBeenCalledTimes(1)

    // Subsequent calls reuse the settled session result without fetching again.
    const r3 = await probeExternalBaseLayer(layer, 'https://skadia.example')
    expect(r3).toBe('reachable')
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })

  it('treats captive-portal HTML 200 responses as unreachable', async () => {
    const fetchMock = vi.fn(
      async () => new Response('<html>login</html>', { status: 200, headers: { 'content-type': 'text/html' } }),
    )
    vi.stubGlobal('fetch', fetchMock)

    const result = await probeExternalBaseLayer(makeLayer(), 'https://skadia.example')
    expect(result).toBe('unreachable')
    expect(getExternalBaseProbeStatus('https://a.tile.example.test')).toBe('unreachable')
  })

  it('treats network errors and non-2xx responses as unreachable', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => {
        throw new TypeError('Failed to fetch')
      }),
    )

    expect(await probeExternalBaseLayer(makeLayer(), 'https://skadia.example')).toBe('unreachable')

    resetOfflineFallbackProbeForTests()
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => new Response('', { status: 503, headers: { 'content-type': 'image/png' } })),
    )

    expect(await probeExternalBaseLayer(makeLayer(), 'https://skadia.example')).toBe('unreachable')
  })

  it('aborts and marks unreachable after the probe timeout', async () => {
    vi.useFakeTimers()
    const fetchMock = vi.fn(
      (_url: string, init?: RequestInit) =>
        new Promise<Response>((_resolve, reject) => {
          init?.signal?.addEventListener('abort', () => {
            reject(new DOMException('Aborted', 'AbortError'))
          })
        }),
    )
    vi.stubGlobal('fetch', fetchMock)

    const pending = probeExternalBaseLayer(makeLayer(), 'https://skadia.example')
    expect(getExternalBaseProbeStatus('https://a.tile.example.test')).toBe('pending')

    await vi.advanceTimersByTimeAsync(EXTERNAL_BASE_PROBE_TIMEOUT_MS + 10)
    expect(await pending).toBe('unreachable')
    expect(getExternalBaseProbeStatus('https://a.tile.example.test')).toBe('unreachable')
  })

  it('allows the offline fallback toast to be consumed only once per session', () => {
    expect(consumeOfflineFallbackToast()).toBe(true)
    expect(consumeOfflineFallbackToast()).toBe(false)
    expect(consumeOfflineFallbackToast()).toBe(false)
  })

  it('tracks reachability independently per external host', async () => {
    const fetchMock = vi.fn(async (url: string) => {
      if (url.includes('broken.example.test')) {
        throw new TypeError('Failed to fetch')
      }
      return new Response('', { status: 200, headers: { 'content-type': 'image/png' } })
    })
    vi.stubGlobal('fetch', fetchMock)

    const brokenLayer = makeLayer({ key: 'topo', url_template: 'https://broken.example.test/{z}/{x}/{y}.png' })
    const healthyLayer = makeLayer({ key: 'osm', url_template: 'https://healthy.example.test/{z}/{x}/{y}.png' })

    expect(await probeExternalBaseLayer(brokenLayer, 'https://skadia.example')).toBe('unreachable')
    expect(await probeExternalBaseLayer(healthyLayer, 'https://skadia.example')).toBe('reachable')
    expect(getExternalBaseProbeStatus('https://broken.example.test')).toBe('unreachable')
    expect(getExternalBaseProbeStatus('https://healthy.example.test')).toBe('reachable')
  })

  it('re-probes an unreachable host in the background and keeps the status until it recovers', async () => {
    vi.useFakeTimers()
    let online = false
    const fetchMock = vi.fn(async () => {
      if (!online) throw new TypeError('Failed to fetch')
      return new Response('', { status: 200, headers: { 'content-type': 'image/png' } })
    })
    vi.stubGlobal('fetch', fetchMock)
    const listener = vi.fn()
    subscribeExternalBaseProbe(listener)
    const origin = 'https://a.tile.example.test'

    expect(await probeExternalBaseLayer(makeLayer(), 'https://skadia.example')).toBe('unreachable')
    expect(fetchMock).toHaveBeenCalledTimes(1)

    // Still offline at the first background retry: status stays unreachable without extra notifications.
    listener.mockClear()
    await vi.advanceTimersByTimeAsync(EXTERNAL_BASE_REPROBE_INTERVAL_MS)
    expect(fetchMock).toHaveBeenCalledTimes(2)
    expect(getExternalBaseProbeStatus(origin)).toBe('unreachable')
    expect(listener).not.toHaveBeenCalled()

    online = true
    await vi.advanceTimersByTimeAsync(EXTERNAL_BASE_REPROBE_INTERVAL_MS)
    expect(fetchMock).toHaveBeenCalledTimes(3)
    expect(getExternalBaseProbeStatus(origin)).toBe('reachable')
    expect(listener).toHaveBeenCalledTimes(1)

    // A reachable host that no map watches is not probed again.
    await vi.advanceTimersByTimeAsync(EXTERNAL_BASE_RECHECK_INTERVAL_MS * 2)
    expect(fetchMock).toHaveBeenCalledTimes(3)
  })

  it('rechecks a watched reachable host and reports a connection lost mid-session', async () => {
    vi.useFakeTimers()
    let online = true
    const fetchMock = vi.fn(async () => {
      if (!online) throw new TypeError('Failed to fetch')
      return new Response('', { status: 200, headers: { 'content-type': 'image/png' } })
    })
    vi.stubGlobal('fetch', fetchMock)
    const listener = vi.fn()
    subscribeExternalBaseProbe(listener)
    const origin = 'https://a.tile.example.test'

    expect(await probeExternalBaseLayer(makeLayer(), 'https://skadia.example')).toBe('reachable')
    const unwatch = watchExternalBaseHost(origin)

    // Still online: the recheck keeps the status without notifying.
    listener.mockClear()
    await vi.advanceTimersByTimeAsync(EXTERNAL_BASE_RECHECK_INTERVAL_MS)
    expect(fetchMock).toHaveBeenCalledTimes(2)
    expect(getExternalBaseProbeStatus(origin)).toBe('reachable')
    expect(listener).not.toHaveBeenCalled()

    // Connection lost: the next recheck flips the host to unreachable.
    online = false
    await vi.advanceTimersByTimeAsync(EXTERNAL_BASE_RECHECK_INTERVAL_MS)
    expect(fetchMock).toHaveBeenCalledTimes(3)
    expect(getExternalBaseProbeStatus(origin)).toBe('unreachable')
    expect(listener).toHaveBeenCalledTimes(1)

    // Once unwatched and recovered, the host returns to reachable via its own
    // background retry and is then no longer rechecked.
    unwatch()
    online = true
    await vi.advanceTimersByTimeAsync(EXTERNAL_BASE_REPROBE_INTERVAL_MS)
    expect(getExternalBaseProbeStatus(origin)).toBe('reachable')
    const calls = fetchMock.mock.calls.length
    await vi.advanceTimersByTimeAsync(EXTERNAL_BASE_RECHECK_INTERVAL_MS * 2)
    expect(fetchMock).toHaveBeenCalledTimes(calls)
  })

  it('keeps rechecking while any watcher of a host remains', async () => {
    vi.useFakeTimers()
    const fetchMock = vi.fn(async () => new Response('', { status: 200, headers: { 'content-type': 'image/png' } }))
    vi.stubGlobal('fetch', fetchMock)
    const origin = 'https://a.tile.example.test'

    await probeExternalBaseLayer(makeLayer(), 'https://skadia.example')
    const unwatchA = watchExternalBaseHost(origin)
    const unwatchB = watchExternalBaseHost(origin)
    unwatchA()
    unwatchA() // idempotent: a second call must not drop the other watcher

    await vi.advanceTimersByTimeAsync(EXTERNAL_BASE_RECHECK_INTERVAL_MS)
    expect(fetchMock).toHaveBeenCalledTimes(2)

    unwatchB()
    await vi.advanceTimersByTimeAsync(EXTERNAL_BASE_RECHECK_INTERVAL_MS * 2)
    expect(fetchMock).toHaveBeenCalledTimes(2)
  })

  it('skips rechecks while the page is hidden', async () => {
    vi.useFakeTimers()
    const fetchMock = vi.fn(async () => new Response('', { status: 200, headers: { 'content-type': 'image/png' } }))
    vi.stubGlobal('fetch', fetchMock)
    const origin = 'https://a.tile.example.test'
    const visibility = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden')

    await probeExternalBaseLayer(makeLayer(), 'https://skadia.example')
    const unwatch = watchExternalBaseHost(origin)
    await vi.advanceTimersByTimeAsync(EXTERNAL_BASE_RECHECK_INTERVAL_MS * 2)
    expect(fetchMock).toHaveBeenCalledTimes(1)

    visibility.mockReturnValue('visible')
    await vi.advanceTimersByTimeAsync(EXTERNAL_BASE_RECHECK_INTERVAL_MS)
    expect(fetchMock).toHaveBeenCalledTimes(2)
    unwatch()
  })

  it('rechecks watched hosts at once when the browser reports going offline', async () => {
    vi.useFakeTimers()
    let online = true
    const fetchMock = vi.fn(async () => {
      if (!online) throw new TypeError('Failed to fetch')
      return new Response('', { status: 200, headers: { 'content-type': 'image/png' } })
    })
    vi.stubGlobal('fetch', fetchMock)
    const origin = 'https://a.tile.example.test'

    await probeExternalBaseLayer(makeLayer(), 'https://skadia.example')
    const unwatch = watchExternalBaseHost(origin)
    await vi.advanceTimersByTimeAsync(EXTERNAL_BASE_REPROBE_MIN_GAP_MS)

    online = false
    window.dispatchEvent(new Event('offline'))
    await vi.advanceTimersByTimeAsync(0)
    expect(fetchMock).toHaveBeenCalledTimes(2)
    expect(getExternalBaseProbeStatus(origin)).toBe('unreachable')
    unwatch()
  })

  it('rate-limits explicit retries of an unreachable host', async () => {
    vi.useFakeTimers()
    let online = false
    const fetchMock = vi.fn(async () => {
      if (!online) throw new TypeError('Failed to fetch')
      return new Response('', { status: 200, headers: { 'content-type': 'image/png' } })
    })
    vi.stubGlobal('fetch', fetchMock)
    const origin = 'https://a.tile.example.test'

    expect(await probeExternalBaseLayer(makeLayer(), 'https://skadia.example')).toBe('unreachable')

    retryExternalBaseProbe(origin)
    expect(fetchMock).toHaveBeenCalledTimes(1)

    online = true
    await vi.advanceTimersByTimeAsync(EXTERNAL_BASE_REPROBE_MIN_GAP_MS)
    retryExternalBaseProbe(origin)
    await vi.advanceTimersByTimeAsync(0)
    expect(fetchMock).toHaveBeenCalledTimes(2)
    expect(getExternalBaseProbeStatus(origin)).toBe('reachable')

    retryExternalBaseProbe(origin)
    expect(fetchMock).toHaveBeenCalledTimes(2)
  })
})
