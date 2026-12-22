import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { MapLayer } from '@/api/mapLayers'
import {
  consumeOfflineFallbackToast,
  EXTERNAL_BASE_PROBE_TIMEOUT_MS,
  EXTERNAL_BASE_RECHECK_INTERVAL_MS,
  EXTERNAL_BASE_REPROBE_INTERVAL_MS,
  EXTERNAL_BASE_REPROBE_MIN_GAP_MS,
  getExternalBaseProbeStatus,
  getOwnOriginProbeStatus,
  isExpectedProbeContentType,
  isExternalBaseLayer,
  MAP_SERVICE_PROBE_TIMEOUT_MS,
  probeExternalBaseLayer,
  resetOfflineFallbackProbeForTests,
  resolveExternalProbeTarget,
  retryExternalBaseProbe,
  subscribeExternalBaseProbe,
  watchExternalBaseProbe,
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
    scope: 'instance',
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
      kind: 'vector',
    })

    const wmsLayer = makeLayer({
      url_template: 'https://wms.example.test/service?bbox={bbox-epsg-3857}',
    })
    expect(resolveExternalProbeTarget(wmsLayer, 'https://skadia.example')).toBeNull()

    const quadkeyLayer = makeLayer({
      url_template: 'https://tiles.example.test/{quadkey}.png',
    })
    // The quadkey of the whole world is empty.
    expect(resolveExternalProbeTarget(quadkeyLayer, 'https://skadia.example')?.url).toBe(
      'https://tiles.example.test/0.png',
    )
    expect(
      resolveExternalProbeTarget(makeLayer({ url_template: 'https://{s}.example.test/{z}/{x}/{y}.png' })),
    ).toBeNull()

    const offline = makeLayer({
      key: 'offline',
      source_kind: 'protomaps_offline',
      url_template: undefined,
    })
    expect(resolveExternalProbeTarget(offline, 'https://skadia.example')).toBeNull()
    expect(isExternalBaseLayer(offline, 'https://skadia.example')).toBe(false)

    const proxied = makeLayer({ proxy_through_backend: true })
    expect(resolveExternalProbeTarget(proxied, 'https://skadia.example')).toBeNull()

    const sameOriginRaster = makeLayer({
      url_template: 'https://skadia.example/local-tiles/{z}/{x}/{y}.png',
    })
    expect(resolveExternalProbeTarget(sameOriginRaster, 'https://skadia.example')).toBeNull()
  })

  it('checks a tile in the middle of the area, also for a map service', () => {
    const area = { bounds_west: 10, bounds_south: 47, bounds_east: 12, bounds_north: 48 }
    const probed = (overrides: Partial<MapLayer>) =>
      resolveExternalProbeTarget(
        makeLayer({ url_template: 'https://tile.example.test/{z}/{x}/{y}.png', ...area, ...overrides }),
        'https://skadia.example',
      )?.url
    // Tiles of zoom 8 are 1.4 degrees wide, the ones of zoom 7 2.8.
    expect(probed({})).toBe('https://tile.example.test/8/135/89.png')
    expect(probed({ max_zoom: 5 })).toBe('https://tile.example.test/5/16/11.png')
    expect(probed({ min_zoom: 10 })).toBe('https://tile.example.test/10/543/358.png')
    expect(
      probed({ url_template: 'https://wms.example.test/{bbox-epsg-3857}/{width}', tile_size: 512, max_zoom: 0 }),
    ).toMatch(/^https:\/\/wms\.example\.test\/-20037508.*\/512$/)
  })

  it('recognizes a map service image or XML description, also a slow or missing image', async () => {
    const probe = (host: string) =>
      probeExternalBaseLayer(
        makeLayer({
          url_template: `https://${host}.example.test/wms?bbox={bbox-epsg-3857}`,
          bounds_west: 10,
          bounds_south: 47,
          bounds_east: 12,
          bounds_north: 48,
        }),
        'https://skadia.example',
      )
    const answer = (status: number, type: string) =>
      vi.stubGlobal(
        'fetch',
        vi.fn(async () => new Response('', { status, headers: { 'content-type': type } })),
      )
    answer(200, 'text/xml')
    await expect(probe('error-description')).resolves.toBe('reachable')
    answer(400, 'application/xml')
    await expect(probe('wrong-scale')).resolves.toBe('reachable')
    answer(200, 'text/html; charset=utf-8')
    await expect(probe('login-page')).resolves.toBe('unreachable')
    answer(403, 'text/xml')
    await expect(probe('refused')).resolves.toBe('unreachable')
    answer(503, 'text/xml')
    await expect(probe('down')).resolves.toBe('unreachable')
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => Promise.reject(new TypeError('Failed to fetch'))),
    )
    await expect(probe('no-connection')).resolves.toBe('unreachable')

    vi.useFakeTimers()
    vi.stubGlobal(
      'fetch',
      vi.fn(
        (_url: string, { signal }: RequestInit) =>
          new Promise((_resolve, reject) => signal?.addEventListener('abort', () => reject(signal.reason))),
      ),
    )
    const slow = probe('slow')
    const settled = vi.fn()
    void slow.then(settled)
    await vi.advanceTimersByTimeAsync(MAP_SERVICE_PROBE_TIMEOUT_MS - 1)
    expect(settled).not.toHaveBeenCalled()
    // Then the check of the own server hangs too.
    await vi.advanceTimersByTimeAsync(1 + EXTERNAL_BASE_PROBE_TIMEOUT_MS)
    expect(settled).toHaveBeenCalledWith('unreachable')
  })

  it.each([
    [429, 'image/png', 'unreachable'],
    [429, 'application/xml', 'unreachable'],
    [200, 'text/plain', 'unreachable'],
    [200, 'application/json', 'unreachable'],
    [404, 'text/html', 'unreachable'],
    [405, 'application/xml', 'unreachable'],
    [200, 'image/png', 'reachable'],
    [400, 'application/vnd.ogc.se_xml; charset=UTF-8', 'reachable'],
    [204, '', 'reachable'],
    [404, 'image/png', 'reachable'],
  ] as const)('classifies a WMS response %s / %s as %s', async (status, type, expected) => {
    const layer = makeLayer({
      url_template: 'https://wms.example.test/service?bbox={bbox-epsg-3857}',
      bounds_west: 10,
      bounds_south: 47,
      bounds_east: 12,
      bounds_north: 48,
    })
    const fetchMock = vi.fn(async (url: string) => {
      if (url.startsWith('https://skadia.example/')) {
        return new Response('{}', { status: 200, headers: { 'content-type': 'application/json' } })
      }
      return new Response(status === 204 ? null : '', { status, headers: type ? { 'content-type': type } : {} })
    })
    vi.stubGlobal('fetch', fetchMock)
    expect(await probeExternalBaseLayer(layer, 'https://skadia.example')).toBe(expected)
    const target = resolveExternalProbeTarget(layer, 'https://skadia.example')!
    expect(getExternalBaseProbeStatus(target.url)).toBe(expected)
    if (expected === 'unreachable') {
      expect(getOwnOriginProbeStatus()).toBe('reachable')
      expect(fetchMock).toHaveBeenCalledTimes(2)
    } else {
      expect(fetchMock).toHaveBeenCalledTimes(1)
    }
  })

  it('validates content types strictly and rejects captive-portal HTML', () => {
    expect(isExpectedProbeContentType('raster', 'image/png')).toBe(true)
    expect(isExpectedProbeContentType('raster', 'image/jpeg; charset=binary')).toBe(true)
    expect(isExpectedProbeContentType('raster', 'text/html; charset=utf-8')).toBe(false)
    expect(isExpectedProbeContentType('raster', 'text/plain')).toBe(false)
    expect(isExpectedProbeContentType('raster', 'application/octet-stream')).toBe(true)
    expect(isExpectedProbeContentType('raster', null)).toBe(true)

    expect(isExpectedProbeContentType('vector', 'application/json')).toBe(true)
    expect(isExpectedProbeContentType('vector', 'application/vnd.mapbox+json; charset=utf-8')).toBe(true)
    expect(isExpectedProbeContentType('vector', 'text/html')).toBe(false)
    expect(isExpectedProbeContentType('vector', null)).toBe(false)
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
    expect(getExternalBaseProbeStatus('https://a.tile.example.test/0/0/0.png')).toBe('reachable')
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
    expect(getExternalBaseProbeStatus('https://a.tile.example.test/0/0/0.png')).toBe('unreachable')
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
    expect(getExternalBaseProbeStatus('https://a.tile.example.test/0/0/0.png')).toBe('pending')

    // The external probe times out, then the own server's check (also hanging) does.
    await vi.advanceTimersByTimeAsync(EXTERNAL_BASE_PROBE_TIMEOUT_MS * 2 + 10)
    expect(await pending).toBe('unreachable')
    expect(getExternalBaseProbeStatus('https://a.tile.example.test/0/0/0.png')).toBe('unreachable')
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
    expect(getExternalBaseProbeStatus('https://broken.example.test/0/0/0.png')).toBe('unreachable')
    expect(getExternalBaseProbeStatus('https://healthy.example.test/0/0/0.png')).toBe('reachable')
  })

  const PROBE_URL = 'https://a.tile.example.test/0/0/0.png'
  const TICK = 5_000

  /** Fetch mock: external tile host follows `state.online`, own origin follows `state.ownOnline`. */
  function connectivityFetch(state: { online: boolean; ownOnline: boolean }) {
    return vi.fn(async (url: string) => {
      const own = !url.includes('tile.example.test')
      if (own ? !state.ownOnline : !state.online) throw new TypeError('Failed to fetch')
      return new Response('', {
        status: own ? 401 : 200,
        headers: { 'content-type': own ? 'application/json' : 'image/png' },
      })
    })
  }
  const externalCalls = (m: ReturnType<typeof vi.fn>) =>
    m.mock.calls.filter(c => String(c[0]).includes('tile.example.test')).length

  it('needs two failed rechecks before a watched reachable host counts as unreachable', async () => {
    vi.useFakeTimers()
    const state = { online: true, ownOnline: true }
    const fetchMock = connectivityFetch(state)
    vi.stubGlobal('fetch', fetchMock)
    const listener = vi.fn()
    subscribeExternalBaseProbe(listener)

    expect(await probeExternalBaseLayer(makeLayer(), 'https://skadia.example')).toBe('reachable')
    const unwatch = watchExternalBaseProbe(PROBE_URL)

    // Still online: the recheck keeps the status without notifying.
    listener.mockClear()
    await vi.advanceTimersByTimeAsync(EXTERNAL_BASE_RECHECK_INTERVAL_MS)
    expect(externalCalls(fetchMock)).toBe(2)
    expect(getExternalBaseProbeStatus(PROBE_URL)).toBe('reachable')
    expect(listener).not.toHaveBeenCalled()

    // One failed recheck does not flip the host ...
    state.online = false
    await vi.advanceTimersByTimeAsync(EXTERNAL_BASE_RECHECK_INTERVAL_MS)
    expect(externalCalls(fetchMock)).toBe(3)
    expect(getExternalBaseProbeStatus(PROBE_URL)).toBe('reachable')
    expect(listener).not.toHaveBeenCalled()

    // ... the second one, after the minimum gap, does and checks the own server.
    await vi.advanceTimersByTimeAsync(EXTERNAL_BASE_REPROBE_MIN_GAP_MS)
    expect(externalCalls(fetchMock)).toBe(4)
    expect(getExternalBaseProbeStatus(PROBE_URL)).toBe('unreachable')
    expect(getOwnOriginProbeStatus()).toBe('reachable')
    expect(listener).toHaveBeenCalled()

    // Recovery: the watched unreachable host is probed again and re-arms the toast.
    expect(consumeOfflineFallbackToast()).toBe(true)
    state.online = true
    await vi.advanceTimersByTimeAsync(EXTERNAL_BASE_REPROBE_INTERVAL_MS)
    expect(getExternalBaseProbeStatus(PROBE_URL)).toBe('reachable')
    expect(consumeOfflineFallbackToast()).toBe(true)
    unwatch()
  })

  it('flips at the first failure when the browser reports offline', async () => {
    vi.useFakeTimers()
    const state = { online: true, ownOnline: true }
    vi.stubGlobal('fetch', connectivityFetch(state))
    const onLine = vi.spyOn(navigator, 'onLine', 'get').mockReturnValue(true)

    await probeExternalBaseLayer(makeLayer(), 'https://skadia.example')
    const unwatch = watchExternalBaseProbe(PROBE_URL)
    await vi.advanceTimersByTimeAsync(EXTERNAL_BASE_REPROBE_MIN_GAP_MS)

    state.online = false
    onLine.mockReturnValue(false)
    window.dispatchEvent(new Event('offline'))
    await vi.advanceTimersByTimeAsync(0)
    expect(getExternalBaseProbeStatus(PROBE_URL)).toBe('unreachable')
    unwatch()
  })

  it('reports the own server unreachable when it does not answer either', async () => {
    vi.useFakeTimers()
    const state = { online: false, ownOnline: false }
    const fetchMock = connectivityFetch(state)
    vi.stubGlobal('fetch', fetchMock)

    expect(await probeExternalBaseLayer(makeLayer(), 'https://skadia.example')).toBe('unreachable')
    await vi.advanceTimersByTimeAsync(0)
    expect(getOwnOriginProbeStatus()).toBe('unreachable')

    // The own server is checked again while a map watches an unreachable host.
    const unwatch = watchExternalBaseProbe(PROBE_URL)
    state.ownOnline = true
    await vi.advanceTimersByTimeAsync(EXTERNAL_BASE_REPROBE_INTERVAL_MS)
    expect(getOwnOriginProbeStatus()).toBe('reachable')
    unwatch()
  })

  it('does not probe in the background without a watching map or while hidden', async () => {
    vi.useFakeTimers()
    const state = { online: false, ownOnline: true }
    const fetchMock = connectivityFetch(state)
    vi.stubGlobal('fetch', fetchMock)

    expect(await probeExternalBaseLayer(makeLayer(), 'https://skadia.example')).toBe('unreachable')
    await vi.advanceTimersByTimeAsync(EXTERNAL_BASE_REPROBE_INTERVAL_MS * 3)
    expect(externalCalls(fetchMock)).toBe(1)

    const visibility = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden')
    const unwatch = watchExternalBaseProbe(PROBE_URL)
    await vi.advanceTimersByTimeAsync(EXTERNAL_BASE_REPROBE_INTERVAL_MS * 2)
    expect(externalCalls(fetchMock)).toBe(1)

    // Becoming visible checks overdue hosts at once.
    visibility.mockReturnValue('visible')
    document.dispatchEvent(new Event('visibilitychange'))
    await vi.advanceTimersByTimeAsync(0)
    expect(externalCalls(fetchMock)).toBe(2)
    unwatch()
  })

  it('keeps checking while any watcher remains and does not restart the interval on remount', async () => {
    vi.useFakeTimers()
    const state = { online: true, ownOnline: true }
    const fetchMock = connectivityFetch(state)
    vi.stubGlobal('fetch', fetchMock)

    await probeExternalBaseLayer(makeLayer(), 'https://skadia.example')
    const unwatchA = watchExternalBaseProbe(PROBE_URL)
    const unwatchB = watchExternalBaseProbe(PROBE_URL)
    unwatchA()
    unwatchA() // idempotent: a second call must not drop the other watcher

    await vi.advanceTimersByTimeAsync(EXTERNAL_BASE_RECHECK_INTERVAL_MS - TICK)
    // A page change shortly before the check is due: unmount and mount again.
    unwatchB()
    const unwatchC = watchExternalBaseProbe(PROBE_URL)
    await vi.advanceTimersByTimeAsync(TICK)
    expect(externalCalls(fetchMock)).toBe(2)

    unwatchC()
    await vi.advanceTimersByTimeAsync(EXTERNAL_BASE_RECHECK_INTERVAL_MS * 2)
    expect(externalCalls(fetchMock)).toBe(2)
  })

  it('probes unreachable hosts at once when the browser comes back online', async () => {
    vi.useFakeTimers()
    const state = { online: false, ownOnline: true }
    const fetchMock = connectivityFetch(state)
    vi.stubGlobal('fetch', fetchMock)

    expect(await probeExternalBaseLayer(makeLayer(), 'https://skadia.example')).toBe('unreachable')
    const unwatch = watchExternalBaseProbe(PROBE_URL)
    state.online = true
    window.dispatchEvent(new Event('online'))
    await vi.advanceTimersByTimeAsync(0)
    expect(externalCalls(fetchMock)).toBe(2)
    expect(getExternalBaseProbeStatus(PROBE_URL)).toBe('reachable')
    unwatch()
  })

  it('forgets an unreachable address that no map uses when the browser comes back online', async () => {
    const fetchMock = connectivityFetch({ online: false, ownOnline: true })
    vi.stubGlobal('fetch', fetchMock)
    expect(await probeExternalBaseLayer(makeLayer(), 'https://skadia.example')).toBe('unreachable')
    window.dispatchEvent(new Event('online'))
    expect(externalCalls(fetchMock)).toBe(1)
    expect(getExternalBaseProbeStatus(PROBE_URL)).toBe('idle')
  })

  it('arms the toast again when a corrected address answers, but not while a used one fails', async () => {
    const failing = makeLayer({ url_template: 'https://failing.example.test/{z}/{x}/{y}.png' })
    const corrected = makeLayer({ url_template: 'https://a.tile.example.test/v2/{z}/{x}/{y}.png' })
    vi.stubGlobal('fetch', connectivityFetch({ online: true, ownOnline: false }))
    expect(await probeExternalBaseLayer(failing, 'https://skadia.example')).toBe('unreachable')
    const unwatch = watchExternalBaseProbe('https://failing.example.test/0/0/0.png')
    expect(consumeOfflineFallbackToast()).toBe(true)

    expect(await probeExternalBaseLayer(makeLayer(), 'https://skadia.example')).toBe('reachable')
    expect(consumeOfflineFallbackToast()).toBe(false)

    unwatch()
    expect(await probeExternalBaseLayer(corrected, 'https://skadia.example')).toBe('reachable')
    expect(consumeOfflineFallbackToast()).toBe(true)
  })

  it('rate-limits explicit retries of an unreachable host', async () => {
    vi.useFakeTimers()
    let online = false
    const fetchMock = vi.fn(async () => {
      if (!online) throw new TypeError('Failed to fetch')
      return new Response('', { status: 200, headers: { 'content-type': 'image/png' } })
    })
    vi.stubGlobal('fetch', fetchMock)

    expect(await probeExternalBaseLayer(makeLayer(), 'https://skadia.example')).toBe('unreachable')

    retryExternalBaseProbe(PROBE_URL)
    expect(externalCalls(fetchMock)).toBe(1)

    online = true
    await vi.advanceTimersByTimeAsync(EXTERNAL_BASE_REPROBE_MIN_GAP_MS)
    retryExternalBaseProbe(PROBE_URL)
    await vi.advanceTimersByTimeAsync(0)
    expect(externalCalls(fetchMock)).toBe(2)
    expect(getExternalBaseProbeStatus(PROBE_URL)).toBe('reachable')

    retryExternalBaseProbe(PROBE_URL)
    expect(externalCalls(fetchMock)).toBe(2)
  })

  it.each([204, 404, 410])('counts a raster host that answers %i as reachable', async status => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => new Response(null, { status, headers: { 'content-type': 'text/html' } })),
    )
    expect(await probeExternalBaseLayer(makeLayer(), 'https://skadia.example')).toBe('reachable')
  })

  it.each([401, 403, 500, 503])('counts a raster host that answers %i as unreachable', async status => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => new Response('', { status, headers: { 'content-type': 'image/png' } })),
    )
    expect(await probeExternalBaseLayer(makeLayer(), 'https://skadia.example')).toBe('unreachable')
  })

  it.each([404, 410])('counts a missing style document (%i) as unreachable', async status => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => new Response(null, { status, headers: { 'content-type': 'application/json' } })),
    )
    const vector = makeLayer({
      source_kind: 'vector_style',
      url_template: undefined,
      style_url: 'https://styles.example.test/sample.json',
    })
    expect(await probeExternalBaseLayer(vector, 'https://skadia.example')).toBe('unreachable')
  })

  it('checks each layer of one host on its own', async () => {
    const layerAt = (path: string) => makeLayer({ url_template: `https://a.tile.example.test/${path}/{z}/{x}/{y}.png` })
    const fetchMock = vi.fn(async (url: string) => {
      if (!url.includes('tile.example.test')) return new Response('', { status: 401 })
      const status = url.includes('/second/') ? 403 : 200
      return new Response('', { status, headers: { 'content-type': 'image/png' } })
    })
    vi.stubGlobal('fetch', fetchMock)

    expect(await probeExternalBaseLayer(layerAt('first'), 'https://skadia.example')).toBe('reachable')
    expect(await probeExternalBaseLayer(layerAt('second'), 'https://skadia.example')).toBe('unreachable')
    expect(getExternalBaseProbeStatus('https://a.tile.example.test/first/0/0/0.png')).toBe('reachable')
    expect(getExternalBaseProbeStatus('https://a.tile.example.test/second/0/0/0.png')).toBe('unreachable')
  })
})

it('does not probe outside an explicit quadkey range, with or without an area', () => {
  const quadkey = makeLayer({ url_template: 'https://tiles.example.org/{quadkey}.png', min_zoom: 0, max_zoom: 0 })
  const area = { bounds_west: 10, bounds_south: 47, bounds_east: 12, bounds_north: 48 }
  expect(resolveExternalProbeTarget(quadkey)).toBeNull()
  expect(resolveExternalProbeTarget({ ...quadkey, ...area })).toBeNull()
  expect(resolveExternalProbeTarget({ ...quadkey, max_zoom: 1 })?.url).toBe('https://tiles.example.org/0.png')
})
