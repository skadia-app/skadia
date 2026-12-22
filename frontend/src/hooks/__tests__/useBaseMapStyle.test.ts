import { act, renderHook, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { MapLayer } from '@/api/mapLayers'
import { MAP_DEFAULTS_STORAGE_KEY } from '@/lib/mapDefaults'
import { renderFingerprint } from '@/lib/mapLayerSource'
import {
  EXTERNAL_BASE_RECHECK_INTERVAL_MS,
  EXTERNAL_BASE_REPROBE_INTERVAL_MS,
  EXTERNAL_BASE_REPROBE_MIN_GAP_MS,
  resetOfflineFallbackProbeForTests,
} from '@/lib/offlineFallbackProbe'

const mapLayersMock = vi.fn()
const useCapabilitiesMock = vi.fn()
const addToastMock = vi.fn()
const mockThemeState = { theme: 'light' as 'light' | 'dark' }
const mockI18nState = { language: 'de-CH' }

vi.mock('@/hooks/useMapLayers', () => ({
  useMapLayersMerged: () => mapLayersMock(),
}))

vi.mock('@/hooks/useCapabilities', () => ({
  useCapabilities: () => useCapabilitiesMock(),
}))

vi.mock('@/lib/theme', () => ({
  useTheme: () => ({ theme: mockThemeState.theme, setTheme: vi.fn(), toggle: vi.fn() }),
}))

vi.mock('@/lib/toast', () => ({
  useOptionalToast: () => ({
    toasts: [],
    addToast: addToastMock,
    removeToast: vi.fn(),
    clearGroup: vi.fn(),
  }),
}))

vi.mock('react-i18next', () => ({
  useTranslation: () => ({ i18n: mockI18nState, t: (k: string) => k }),
}))

import { useBaseMapStyle } from '@/hooks/useBaseMapStyle'

function makeLayer(key: string, overrides: Partial<MapLayer> = {}): MapLayer {
  return {
    id: key === 'osm' ? 1 : 2,
    key,
    role: 'base',
    name: key,
    source_kind: 'raster_tiles',
    url_template: `https://tiles.example.test/${key}/{z}/{x}/{y}.png`,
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

/** Key of a layer plus everything its map source is built from. */
const styleKeyOf = (layer: MapLayer) => `${layer.key}:${renderFingerprint(layer)}`

describe('useBaseMapStyle', () => {
  const osmLayer = makeLayer('osm', { id: 1 })
  const topoLayer = makeLayer('topo', { id: 2 })

  beforeEach(() => {
    localStorage.clear()
    resetOfflineFallbackProbeForTests()
    mockThemeState.theme = 'light'
    mockI18nState.language = 'de-CH'
    mapLayersMock.mockReset()
    useCapabilitiesMock.mockReset()
    addToastMock.mockReset()
  })

  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('returns null style while map layers or capabilities are loading', () => {
    mapLayersMock.mockReturnValue({
      isLoading: true,
      capabilitiesLoading: true,
      base: [osmLayer],
      overlay: [],
      disabled: [],
      raw: [osmLayer],
      systemVisibility: {},
    })
    useCapabilitiesMock.mockReturnValue({ data: undefined, isLoading: true })

    const { result } = renderHook(() => useBaseMapStyle())
    expect(result.current.isLoading).toBe(true)
    expect(result.current.layer).toBeNull()
    expect(result.current.style).toBeNull()
    expect(result.current.styleKey).toBeNull()
  })

  it('uses the stored defaultBaseStyle from skadia-map-defaults when no selectedKey is given', () => {
    localStorage.setItem(MAP_DEFAULTS_STORAGE_KEY, JSON.stringify({ defaultBaseStyle: 'topo' }))
    mapLayersMock.mockReturnValue({
      isLoading: false,
      capabilitiesLoading: false,
      base: [osmLayer, topoLayer],
      overlay: [],
      disabled: [],
      raw: [osmLayer, topoLayer],
      systemVisibility: {},
    })
    useCapabilitiesMock.mockReturnValue({ data: {}, isLoading: false })

    const { result } = renderHook(() => useBaseMapStyle())
    expect(result.current.isLoading).toBe(false)
    expect(result.current.layer?.key).toBe('topo')
    expect(result.current.styleKey).toBe(styleKeyOf(topoLayer))
    expect(result.current.style).not.toBeNull()
  })

  it('prefers an explicit selectedKey over the stored default', () => {
    localStorage.setItem(MAP_DEFAULTS_STORAGE_KEY, JSON.stringify({ defaultBaseStyle: 'topo' }))
    mapLayersMock.mockReturnValue({
      isLoading: false,
      capabilitiesLoading: false,
      base: [osmLayer, topoLayer],
      overlay: [],
      disabled: [],
      raw: [osmLayer, topoLayer],
      systemVisibility: {},
    })
    useCapabilitiesMock.mockReturnValue({ data: {}, isLoading: false })

    const { result } = renderHook(() => useBaseMapStyle({ selectedKey: 'osm' }))
    expect(result.current.layer?.key).toBe('osm')
    expect(result.current.styleKey).toBe(styleKeyOf(osmLayer))
  })

  it('falls back to base[0] without mutating localStorage when the stored key is absent', () => {
    localStorage.setItem(MAP_DEFAULTS_STORAGE_KEY, JSON.stringify({ defaultBaseStyle: 'local' }))
    mapLayersMock.mockReturnValue({
      isLoading: false,
      capabilitiesLoading: false,
      base: [osmLayer, topoLayer],
      overlay: [],
      disabled: [],
      raw: [osmLayer, topoLayer],
      systemVisibility: {},
    })
    useCapabilitiesMock.mockReturnValue({ data: {}, isLoading: false })

    const { result } = renderHook(() => useBaseMapStyle())
    expect(result.current.layer?.key).toBe('osm')
    expect(JSON.parse(localStorage.getItem(MAP_DEFAULTS_STORAGE_KEY) ?? '{}')).toEqual({
      defaultBaseStyle: 'local',
    })
  })

  it('switches cleanly once capabilities finish loading and reveal a capability-gated default', () => {
    localStorage.setItem(MAP_DEFAULTS_STORAGE_KEY, JSON.stringify({ defaultBaseStyle: 'topo' }))
    mapLayersMock.mockReturnValue({
      isLoading: true,
      capabilitiesLoading: true,
      base: [osmLayer],
      overlay: [],
      disabled: [],
      raw: [osmLayer, topoLayer],
      systemVisibility: {},
    })
    useCapabilitiesMock.mockReturnValue({ data: undefined, isLoading: true })

    const { result, rerender } = renderHook(() => useBaseMapStyle())
    expect(result.current.style).toBeNull()

    mapLayersMock.mockReturnValue({
      isLoading: false,
      capabilitiesLoading: false,
      base: [osmLayer, topoLayer],
      overlay: [],
      disabled: [],
      raw: [osmLayer, topoLayer],
      systemVisibility: {},
    })
    useCapabilitiesMock.mockReturnValue({ data: {}, isLoading: false })

    rerender()
    expect(result.current.isLoading).toBe(false)
    expect(result.current.layer?.key).toBe('topo')
    expect(result.current.styleKey).toBe(styleKeyOf(topoLayer))
  })

  it('includes theme flavor and normalized language in styleKey for protomaps_offline', () => {
    const offlineLayer = makeLayer('offline', {
      id: 3,
      source_kind: 'protomaps_offline',
      url_template: undefined,
      requires_capability: 'offline_map',
    })
    mapLayersMock.mockReturnValue({
      isLoading: false,
      capabilitiesLoading: false,
      base: [osmLayer, offlineLayer],
      overlay: [],
      disabled: [],
      raw: [osmLayer, offlineLayer],
      systemVisibility: {},
    })
    useCapabilitiesMock.mockReturnValue({ data: { offline_map: true }, isLoading: false })

    const { result, rerender } = renderHook(() => useBaseMapStyle({ selectedKey: 'offline' }))
    expect(result.current.styleKey).toBe(`${styleKeyOf(offlineLayer)}:light:de`)

    mockThemeState.theme = 'dark'
    rerender()
    expect(result.current.styleKey).toBe(`${styleKeyOf(offlineLayer)}:dark:de`)

    mockI18nState.language = 'fr-FR'
    rerender()
    expect(result.current.styleKey).toBe(`${styleKeyOf(offlineLayer)}:dark:fr`)
  })

  it('keeps the external layer when reachable and emits no fallback toast', async () => {
    const offlineLayer = makeLayer('offline', {
      id: 3,
      source_kind: 'protomaps_offline',
      url_template: undefined,
      requires_capability: 'offline_map',
    })
    const fetchMock = vi.fn(async () => new Response('', { status: 200, headers: { 'content-type': 'image/png' } }))
    vi.stubGlobal('fetch', fetchMock)

    mapLayersMock.mockReturnValue({
      isLoading: false,
      capabilitiesLoading: false,
      base: [osmLayer, offlineLayer],
      overlay: [],
      disabled: [],
      raw: [osmLayer, offlineLayer],
      systemVisibility: {},
    })
    useCapabilitiesMock.mockReturnValue({ data: { offline_map: true }, isLoading: false })

    const { result } = renderHook(() => useBaseMapStyle({ selectedKey: 'osm' }))

    await waitFor(() => {
      expect(result.current.isLoading).toBe(false)
      expect(result.current.layer?.key).toBe('osm')
    })
    expect(result.current.isFallbackActive).toBe(false)
    expect(addToastMock).not.toHaveBeenCalled()
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })

  describe('mid-session connectivity', () => {
    const offlineLayer = makeLayer('offline', {
      id: 3,
      source_kind: 'protomaps_offline',
      url_template: undefined,
      requires_capability: 'offline_map',
    })
    const state = { online: true, ownOnline: true }
    let fetchMock: ReturnType<typeof vi.fn>
    const externalCalls = () => fetchMock.mock.calls.filter(c => String(c[0]).includes('tiles.example.test')).length

    async function advance(ms: number) {
      await act(async () => {
        await vi.advanceTimersByTimeAsync(ms)
      })
    }

    beforeEach(() => {
      vi.useFakeTimers()
      state.online = true
      state.ownOnline = true
      fetchMock = vi.fn(async (url: string) => {
        const own = !url.includes('tiles.example.test')
        if (own ? !state.ownOnline : !state.online) throw new TypeError('Failed to fetch')
        return new Response('', { status: 200, headers: { 'content-type': own ? 'application/json' : 'image/png' } })
      })
      vi.stubGlobal('fetch', fetchMock)
      mapLayersMock.mockReturnValue({
        isLoading: false,
        capabilitiesLoading: false,
        base: [osmLayer, offlineLayer],
        overlay: [],
        disabled: [],
        raw: [osmLayer, offlineLayer],
        systemVisibility: {},
      })
      useCapabilitiesMock.mockReturnValue({ data: { offline_map: true }, isLoading: false })
    })

    afterEach(() => {
      vi.useRealTimers()
    })

    // Two failed checks: the regular recheck and one after the minimum gap.
    const LOSS_DETECTED_MS = EXTERNAL_BASE_RECHECK_INTERVAL_MS + EXTERNAL_BASE_REPROBE_MIN_GAP_MS

    it('moves a mounted map to offline when the connection drops and back when it returns', async () => {
      const { result } = renderHook(() => useBaseMapStyle({ selectedKey: 'osm' }))
      await advance(0)
      expect(result.current.layer?.key).toBe('osm')

      state.online = false
      await advance(LOSS_DETECTED_MS)
      expect(result.current.layer?.key).toBe('offline')
      expect(result.current.isFallbackActive).toBe(true)
      expect(addToastMock).toHaveBeenCalledTimes(1)

      state.online = true
      await advance(EXTERNAL_BASE_REPROBE_INTERVAL_MS)
      expect(result.current.layer?.key).toBe('osm')
      expect(result.current.isFallbackActive).toBe(false)
    })

    it('keeps the external layer when the own server does not answer either', async () => {
      const { result } = renderHook(() => useBaseMapStyle({ selectedKey: 'osm' }))
      await advance(0)

      state.online = false
      state.ownOnline = false
      await advance(LOSS_DETECTED_MS)
      expect(result.current.layer?.key).toBe('osm')
      expect(result.current.isFallbackActive).toBe(false)
      expect(addToastMock).not.toHaveBeenCalled()
    })

    it('checks each layer of two maps on one host once, then only at the regular interval', async () => {
      mapLayersMock.mockImplementation(() => ({
        isLoading: false,
        capabilitiesLoading: false,
        // New objects on every render, like a refetched catalog.
        base: [{ ...osmLayer }, { ...topoLayer }, { ...offlineLayer }],
        overlay: [],
        disabled: [],
        raw: [],
        systemVisibility: {},
      }))
      const first = renderHook(() => useBaseMapStyle({ selectedKey: 'osm' }))
      const second = renderHook(() => useBaseMapStyle({ selectedKey: 'topo' }))
      await advance(0)
      expect(first.result.current.layer?.key).toBe('osm')
      expect(second.result.current.layer?.key).toBe('topo')
      expect(externalCalls()).toBe(2)

      first.rerender()
      second.rerender()
      await advance(EXTERNAL_BASE_RECHECK_INTERVAL_MS - 5_000)
      expect(externalCalls()).toBe(2)
      await advance(5_000)
      expect(externalCalls()).toBe(4)
    })

    it('checks the address of a layer picked later on the same host', async () => {
      mapLayersMock.mockReturnValue({
        isLoading: false,
        capabilitiesLoading: false,
        base: [osmLayer, topoLayer, offlineLayer],
        overlay: [],
        disabled: [],
        raw: [],
        systemVisibility: {},
      })
      const { result, rerender } = renderHook(({ key }) => useBaseMapStyle({ selectedKey: key }), {
        initialProps: { key: 'osm' },
      })
      await advance(0)
      rerender({ key: 'topo' })
      // The map keeps its layer until the new address has answered.
      expect(result.current.layer?.key).toBe('osm')
      await advance(0)
      expect(fetchMock).toHaveBeenLastCalledWith('https://tiles.example.test/topo/0/0/0.png', expect.anything())
      expect(result.current.layer?.key).toBe('topo')
    })

    it('keeps a map that has no tile at the checked position', async () => {
      fetchMock.mockImplementation(async () => new Response('not found', { status: 404 }))
      const { result } = renderHook(() => useBaseMapStyle({ selectedKey: 'osm' }))
      await advance(LOSS_DETECTED_MS)
      expect(result.current.layer?.key).toBe('osm')
      expect(result.current.isFallbackActive).toBe(false)
      expect(addToastMock).not.toHaveBeenCalled()
    })

    it('stops checking once the map unmounts', async () => {
      const { unmount } = renderHook(() => useBaseMapStyle({ selectedKey: 'osm' }))
      await advance(0)
      expect(externalCalls()).toBe(1)

      unmount()
      await advance(EXTERNAL_BASE_RECHECK_INTERVAL_MS * 3)
      expect(externalCalls()).toBe(1)
    })
  })

  it('falls back to offline for the session, toasts once across maps, and never mutates localStorage', async () => {
    const offlineLayer = makeLayer('offline', {
      id: 3,
      source_kind: 'protomaps_offline',
      url_template: undefined,
      requires_capability: 'offline_map',
    })
    localStorage.setItem(MAP_DEFAULTS_STORAGE_KEY, JSON.stringify({ defaultBaseStyle: 'topo' }))

    const fetchMock = vi.fn(
      async (_url: string) =>
        new Response('<html>captive portal</html>', { status: 200, headers: { 'content-type': 'text/html' } }),
    )
    vi.stubGlobal('fetch', fetchMock)

    mapLayersMock.mockReturnValue({
      isLoading: false,
      capabilitiesLoading: false,
      base: [osmLayer, topoLayer, offlineLayer],
      overlay: [],
      disabled: [],
      raw: [osmLayer, topoLayer, offlineLayer],
      systemVisibility: {},
    })
    useCapabilitiesMock.mockReturnValue({ data: { offline_map: true }, isLoading: false })

    const first = renderHook(() => useBaseMapStyle())
    const second = renderHook(() => useBaseMapStyle({ selectedKey: 'osm' }))

    await waitFor(() => {
      expect(first.result.current.isLoading).toBe(false)
      expect(first.result.current.layer?.key).toBe('offline')
      expect(second.result.current.layer?.key).toBe('offline')
    })

    expect(first.result.current.isFallbackActive).toBe(true)
    expect(second.result.current.isFallbackActive).toBe(true)
    // One probe per layer on the shared external host (plus the check of the own server).
    expect(fetchMock.mock.calls.filter(c => String(c[0]).includes('tiles.example.test'))).toHaveLength(2)
    expect(addToastMock).toHaveBeenCalledTimes(1)
    expect(addToastMock).toHaveBeenCalledWith(
      expect.objectContaining({
        type: 'info',
        title: 'map.offlineFallback.title',
      }),
    )

    // The global default remains unchanged. Account viewport writes are covered by useMapViewport.test.tsx.
    expect(JSON.parse(localStorage.getItem(MAP_DEFAULTS_STORAGE_KEY) ?? '{}')).toEqual({ defaultBaseStyle: 'topo' })

    // Simulated reload with internet restores the stored choice.
    first.unmount()
    second.unmount()
    resetOfflineFallbackProbeForTests()
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => new Response('', { status: 200, headers: { 'content-type': 'image/png' } })),
    )

    const reloaded = renderHook(() => useBaseMapStyle())
    await waitFor(() => {
      expect(reloaded.result.current.isLoading).toBe(false)
      expect(reloaded.result.current.layer?.key).toBe('topo')
    })
    expect(reloaded.result.current.isFallbackActive).toBe(false)
  })

  it('keeps the current layer while a newly selected external host is probed', async () => {
    const offlineLayer = makeLayer('offline', {
      id: 3,
      source_kind: 'protomaps_offline',
      url_template: undefined,
      requires_capability: 'offline_map',
    })
    const otherHostLayer = makeLayer('other', {
      id: 4,
      url_template: 'https://other.example.test/{z}/{x}/{y}.png',
    })
    const pending: { release: (() => void) | null } = { release: null }
    const fetchMock = vi.fn((url: string) => {
      if (new URL(url).host === 'other.example.test') {
        return new Promise<Response>(resolve => {
          pending.release = () => resolve(new Response('', { status: 200, headers: { 'content-type': 'image/png' } }))
        })
      }
      return Promise.resolve(new Response('', { status: 200, headers: { 'content-type': 'image/png' } }))
    })
    vi.stubGlobal('fetch', fetchMock)

    mapLayersMock.mockReturnValue({
      isLoading: false,
      capabilitiesLoading: false,
      base: [osmLayer, otherHostLayer, offlineLayer],
      overlay: [],
      disabled: [],
      raw: [osmLayer, otherHostLayer, offlineLayer],
      systemVisibility: {},
    })
    useCapabilitiesMock.mockReturnValue({ data: { offline_map: true }, isLoading: false })

    const { result, rerender } = renderHook(({ key }) => useBaseMapStyle({ selectedKey: key }), {
      initialProps: { key: 'osm' },
    })
    await waitFor(() => {
      expect(result.current.layer?.key).toBe('osm')
    })

    rerender({ key: 'other' })
    // While the new host is probed the map keeps a style instead of getting null.
    expect(result.current.isLoading).toBe(false)
    expect(result.current.layer?.key).toBe('osm')
    expect(result.current.style).not.toBeNull()

    await waitFor(() => expect(pending.release).not.toBeNull())
    pending.release?.()
    await waitFor(() => {
      expect(result.current.layer?.key).toBe('other')
    })
  })
  describe('when the active layer is edited', () => {
    const offlineLayer = makeLayer('offline', {
      id: 3,
      source_kind: 'protomaps_offline',
      url_template: undefined,
      requires_capability: 'offline_map',
    })

    function provide(...base: MapLayer[]) {
      mapLayersMock.mockReturnValue({
        isLoading: false,
        capabilitiesLoading: false,
        base,
        overlay: [],
        disabled: [],
        raw: base,
        systemVisibility: {},
      })
      useCapabilitiesMock.mockReturnValue({ data: { offline_map: true }, isLoading: false })
    }

    it('changes the style key with the address but not with name, order or opacity', () => {
      provide(osmLayer)
      const { result, rerender } = renderHook(() => useBaseMapStyle({ selectedKey: 'osm' }))
      const before = result.current.styleKey

      provide({ ...osmLayer, name: 'Renamed', sort_order: 9, default_opacity: 50, updated_at: '2030-01-01T00:00:00Z' })
      rerender()
      expect(result.current.layer?.name).toBe('Renamed')
      expect(result.current.styleKey).toBe(before)

      provide({ ...osmLayer, url_template: 'https://tiles.example.test/v2/{z}/{x}/{y}.png' })
      rerender()
      expect(result.current.styleKey).not.toBe(before)
      expect(JSON.stringify(result.current.style)).toContain('/v2/')
    })

    it('keeps the previous address until the host of the new one was checked', async () => {
      const pending: { release: (() => void) | null } = { release: null }
      const image = () => new Response('', { status: 200, headers: { 'content-type': 'image/png' } })
      vi.stubGlobal(
        'fetch',
        vi.fn((url: string) =>
          new URL(url).host === 'moved.example.test'
            ? new Promise<Response>(resolve => {
                pending.release = () => resolve(image())
              })
            : Promise.resolve(image()),
        ),
      )
      provide(osmLayer, offlineLayer)
      const { result, rerender } = renderHook(() => useBaseMapStyle({ selectedKey: 'osm' }))
      await waitFor(() => expect(result.current.styleKey).toBe(styleKeyOf(osmLayer)))

      const moved = { ...osmLayer, url_template: 'https://moved.example.test/{z}/{x}/{y}.png' }
      provide(moved, offlineLayer)
      rerender()
      await waitFor(() => expect(pending.release).not.toBeNull())
      expect(result.current.styleKey).toBe(styleKeyOf(osmLayer))
      expect(JSON.stringify(result.current.style)).not.toContain('moved.example.test')
      expect(result.current.isLoading).toBe(false)

      pending.release?.()
      await waitFor(() => expect(result.current.styleKey).toBe(styleKeyOf(moved)))
      expect(JSON.stringify(result.current.style)).toContain('moved.example.test')
    })
  })

  describe('with own base maps', () => {
    const ownLayer = makeLayer('user-base-5', { id: 1, scope: 'user', is_system: false })

    function provide(
      base: MapLayer[],
      state: { isLoading?: boolean; userLayersLoading?: boolean; raw?: MapLayer[] } = {},
    ) {
      mapLayersMock.mockReturnValue({
        isLoading: false,
        capabilitiesLoading: false,
        userLayersLoading: false,
        base,
        overlay: [],
        disabled: [],
        raw: [],
        systemVisibility: {},
        ...state,
      })
      useCapabilitiesMock.mockReturnValue({ data: {}, isLoading: false })
    }

    it('waits for the own maps when one of them is the default, then shows it', () => {
      localStorage.setItem(MAP_DEFAULTS_STORAGE_KEY, JSON.stringify({ defaultBaseStyle: 'user-base-5' }))
      provide([osmLayer], { userLayersLoading: true })
      const { result, rerender } = renderHook(() => useBaseMapStyle())
      expect(result.current.isLoading).toBe(true)
      expect(result.current.style).toBeNull()

      provide([osmLayer, ownLayer])
      rerender()
      expect(result.current.isLoading).toBe(false)
      expect(result.current.layer?.key).toBe('user-base-5')
      expect(result.current.selectedKey).toBe('user-base-5')
    })

    it('does not wait for them when an instance map is requested', () => {
      provide([osmLayer, topoLayer], { userLayersLoading: true })
      const { result } = renderHook(() => useBaseMapStyle({ selectedKey: 'topo' }))
      expect(result.current.isLoading).toBe(false)
      expect(result.current.layer?.key).toBe('topo')
    })

    it('does not wait for them when an older instance map has such a key', () => {
      const older = makeLayer('user-base-5')
      provide([osmLayer, older], { userLayersLoading: true, raw: [osmLayer, older] })
      const { result } = renderHook(() => useBaseMapStyle({ selectedKey: 'user-base-5' }))
      expect(result.current.isLoading).toBe(false)
      expect(result.current.layer).toBe(older)
    })

    it('shows an instance map when the own maps fail and keeps the stored default', () => {
      const stored = JSON.stringify({ defaultBaseStyle: 'user-base-5' })
      localStorage.setItem(MAP_DEFAULTS_STORAGE_KEY, stored)
      provide([osmLayer])
      const { result, rerender } = renderHook(() => useBaseMapStyle())
      expect(result.current.layer?.key).toBe('osm')
      expect(result.current.selectedKey).toBe('osm')
      expect(localStorage.getItem(MAP_DEFAULTS_STORAGE_KEY)).toBe(stored)

      // A later successful retry brings the chosen map back.
      provide([osmLayer, ownLayer])
      rerender()
      expect(result.current.layer?.key).toBe('user-base-5')
    })

    it('keeps the shown map while own maps load again', () => {
      provide([osmLayer])
      const { result, rerender } = renderHook(() => useBaseMapStyle({ selectedKey: 'user-base-5' }))
      expect(result.current.layer?.key).toBe('osm')

      provide([osmLayer], { userLayersLoading: true })
      rerender()
      expect(result.current.isLoading).toBe(false)
      expect(result.current.style).not.toBeNull()
    })
  })
})
