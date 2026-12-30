import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import MapFullscreen from '../MapFullscreen'
import { apiDownload } from '@/api/client'
import type { GeoTag, StreamPoint } from '@/api/types'
import { i18n } from '@/i18n/i18n'
import { expectMarkupNameAsText, MARKUP_NAME } from '@/test/markupText'

const mocks = vi.hoisted(() => {
  const instances: FakeMap[] = []
  const teardownOrder: string[] = []
  const observers: Array<{ callback: () => void; disconnect: ReturnType<typeof vi.fn> }> = []
  const markers: Array<{ element: HTMLElement; remove: ReturnType<typeof vi.fn> }> = []
  const popupHtml: string[] = []
  const popups: Array<{ remove: ReturnType<typeof vi.fn> }> = []
  const user = { locale: 'en', units: 'metric' as 'metric' | 'imperial' }
  const baseStyleState = {
    styleKey: 'osm',
    baseLayers: [] as { key: string; name: string; is_system: boolean }[],
    style: { version: 8, sources: {}, layers: [] } as Record<string, unknown> | null,
  }
  type Handler = (event: unknown) => void
  class FakeMap {
    sources = new Map<string, { setData: ReturnType<typeof vi.fn> }>()
    layers = new Set<string>()
    handlers: Array<{ event: string; layer?: string; cb: Handler }> = []
    addControl = vi.fn()
    remove = vi.fn(() => teardownOrder.push('map'))
    resize = vi.fn()
    fitBounds = vi.fn()
    jumpTo = vi.fn()
    getCenter = vi.fn(() => ({ lng: 11, lat: 47 }))
    getZoom = vi.fn(() => 10)
    hasImage = vi.fn(() => false)
    setMissingStyleImageResolver = vi.fn()
    addImage = vi.fn()
    isStyleLoaded = vi.fn(() => true)
    setStyle = vi.fn(() => {
      this.sources.clear()
      this.layers.clear()
    })
    setLayoutProperty = vi.fn()
    setPaintProperty = vi.fn()
    setFilter = vi.fn()
    getCanvas = vi.fn(() => ({ style: { cursor: '' } }))
    on = vi.fn((event: string, layerOrCb: string | Handler, maybeCb?: Handler) => {
      if (typeof layerOrCb === 'function') this.handlers.push({ event, cb: layerOrCb })
      else if (maybeCb) this.handlers.push({ event, layer: layerOrCb, cb: maybeCb })
      return this
    })
    once = vi.fn(() => this)
    off = vi.fn()
    addSource = vi.fn((id: string) => {
      this.sources.set(id, { setData: vi.fn() })
    })
    getSource = vi.fn((id: string) => this.sources.get(id))
    removeSource = vi.fn((id: string) => {
      this.sources.delete(id)
    })
    addLayer = vi.fn((layer: { id: string }) => {
      this.layers.add(layer.id)
    })
    getLayer = vi.fn((id: string) => (this.layers.has(id) ? { id } : undefined))
    removeLayer = vi.fn((id: string) => {
      this.layers.delete(id)
    })
    trigger(event: string, layer?: string, payload: unknown = {}) {
      for (const h of this.handlers) if (h.event === event && h.layer === layer) h.cb(payload)
    }
    layerHandlerCount(event: string, layer: string) {
      return this.handlers.filter(h => h.event === event && h.layer === layer).length
    }
  }
  return { instances, teardownOrder, observers, markers, popupHtml, popups, user, baseStyleState, FakeMap }
})

vi.mock('maplibre-gl', () => {
  const api = {
    Map: class extends mocks.FakeMap {
      constructor() {
        super()
        mocks.instances.push(this)
      }
    },
    Marker: class {
      constructor(public elementOptions: { element: HTMLElement }) {
        mocks.markers.push(this)
      }
      get element() {
        return this.elementOptions.element
      }
      setLngLat = vi.fn(() => this)
      addTo = vi.fn(() => this)
      remove = vi.fn()
    },
    Popup: class {
      constructor() {
        mocks.popups.push(this)
      }
      setLngLat = vi.fn(() => this)
      setHTML = vi.fn((html: string) => {
        mocks.popupHtml.push(html)
        return this
      })
      addTo = vi.fn(() => this)
      remove = vi.fn()
    },
    NavigationControl: class {},
    LngLatBounds: class {
      extend = vi.fn(() => this)
    },
  }
  return { ...api, default: api }
})

vi.mock('@/providers/UserProvider', () => ({ useUser: () => mocks.user }))
vi.mock('@/hooks/useEscapeKey', () => ({ useEscapeKey: vi.fn() }))
vi.mock('@/hooks/useECharts', () => ({ useECharts: () => ({ current: null }) }))
vi.mock('@/components/activity/useMetricColoring', async () => {
  const { useEffect } = await import('react')
  return {
    useMetricColoring: ({ map }: { map: unknown }) => {
      useEffect(() => {
        if (map)
          return () => {
            mocks.teardownOrder.push('metric')
          }
      }, [map])
      return { metric: 'sport', scale: null, modeByMetric: {}, effectiveMode: null }
    },
  }
})
vi.mock('@/components/activity/MapColorDropdown', () => ({ default: () => null }))
vi.mock('@/components/activity/MapColorLegend', () => ({ default: () => null }))
vi.mock('@/api/activityPhotos', () => ({ listActivityPhotos: vi.fn(async () => []) }))
vi.mock('@/api/activities', () => ({ fetchActivityTrack: vi.fn() }))
vi.mock('@/api/client', () => ({ apiClient: vi.fn(async () => ({ user_id: 'u1' })), apiDownload: vi.fn() }))
vi.mock('@/hooks/useBaseMapStyle', () => ({
  useBaseMapStyle: (options?: { selectedKey?: string | null }) => ({
    selectedKey: options?.selectedKey ?? 'osm',
    style: mocks.baseStyleState.style,
    styleKey: mocks.baseStyleState.styleKey,
    layer: null,
    isLoading: false,
    isFallbackActive: false,
    baseLayers: mocks.baseStyleState.baseLayers,
    disabledLayers: [],
    flavor: 'light',
  }),
}))

const streams: StreamPoint[] = [
  { time: '2026-01-01T00:00:00Z', lat: 47.0, lng: 11.0, distance_m: 0, altitude_m: 1000 },
  { time: '2026-01-01T00:01:00Z', lat: 47.1, lng: 11.1, distance_m: 1000, altitude_m: 1100 },
  { time: '2026-01-01T00:02:00Z', lat: 47.2, lng: 11.2, distance_m: 2000, altitude_m: 1200 },
]

function summitTag(name: string, ele: number): GeoTag {
  return {
    id: name,
    activity_id: 'a1',
    category: 'summit',
    name,
    lat: 47.1,
    lng: 11.1,
    ele_m: ele,
    created_at: '2026-01-01T00:00:00Z',
  }
}

const SUMMITS_LAYER = 'fullscreen-summits-layer'

describe('MapFullscreen summit markers', () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const view = (geoTags: GeoTag[], onClose = vi.fn()) => (
    <QueryClientProvider client={client}>
      <MapFullscreen
        streams={streams}
        sportColor="#f97316"
        sportType="running"
        hasGps
        onClose={onClose}
        activityId="a1"
        geoTags={geoTags}
      />
    </QueryClientProvider>
  )

  beforeEach(async () => {
    await i18n.changeLanguage('en')
    vi.mocked(apiDownload).mockReset()
    mocks.instances.length = 0
    mocks.teardownOrder.length = 0
    mocks.markers.length = 0
    mocks.popupHtml.length = 0
    mocks.popups.length = 0
    mocks.user.units = 'metric'
    mocks.baseStyleState.styleKey = 'osm'
    mocks.baseStyleState.baseLayers = []
    mocks.baseStyleState.style = { version: 8, sources: {}, layers: [] }
    mocks.observers.length = 0
    vi.stubGlobal(
      'ResizeObserver',
      class {
        constructor(public callback: () => void) {
          mocks.observers.push(this)
        }
        observe = vi.fn()
        disconnect = vi.fn()
      },
    )
    vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(800)
    vi.spyOn(HTMLElement.prototype, 'clientHeight', 'get').mockReturnValue(600)
  })

  afterEach(() => {
    client.clear()
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
  })

  it('retries deferred initialization on style arrival and then on nonzero container size', () => {
    mocks.baseStyleState.style = null
    vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(0)
    const { rerender } = render(view([]))
    expect(mocks.instances).toHaveLength(0)
    mocks.baseStyleState.style = { version: 8, sources: {}, layers: [] }
    mocks.baseStyleState.styleKey = 'offline:light:en'
    rerender(view([]))
    expect(mocks.instances).toHaveLength(0)
    vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(800)
    act(() => mocks.observers[0].callback())
    expect(mocks.instances).toHaveLength(1)
    act(() => mocks.observers[0].callback())
    expect(mocks.instances).toHaveLength(1)
    expect(mocks.instances[0].resize).toHaveBeenCalledTimes(1)
  })

  it('initializes on late style arrival without a resize and restores camera without refitting', () => {
    mocks.baseStyleState.style = null
    const { rerender } = render(view([]))
    expect(mocks.instances).toHaveLength(0)
    mocks.baseStyleState.style = { version: 8, sources: {}, layers: [] }
    mocks.baseStyleState.styleKey = 'offline:light:en'
    rerender(view([]))
    const map = mocks.instances[0]
    act(() => {
      map.trigger('style.load')
      map.trigger('load')
    })
    expect(map.fitBounds).toHaveBeenCalledTimes(1)
    mocks.baseStyleState.styleKey = 'offline:dark:en'
    rerender(view([]))
    expect(map.setStyle).toHaveBeenCalledTimes(1)
    act(() => map.trigger('style.load'))
    expect(map.jumpTo).toHaveBeenCalledExactlyOnceWith({ center: { lng: 11, lat: 47 }, zoom: 10 })
    expect(map.fitBounds).toHaveBeenCalledTimes(1)
    expect(map.sources.has('track')).toBe(true)
    // Short, separately colored lines must survive tiling even at overview zoom.
    const trackSources = map.addSource.mock.calls.filter(([id]) => id === 'track')
    expect(trackSources).toEqual([
      ['track', expect.objectContaining({ tolerance: 0 })],
      ['track', expect.objectContaining({ tolerance: 0 })],
    ])
  })

  it('disconnects deferred initialization on unmount and restores body scrolling', () => {
    mocks.baseStyleState.style = null
    document.body.style.overflow = 'auto'
    const { unmount } = render(view([]))
    const observer = mocks.observers[0]
    expect(document.body.style.overflow).toBe('hidden')
    unmount()
    expect(observer.disconnect).toHaveBeenCalledTimes(1)
    expect(document.body.style.overflow).toBe('auto')
    mocks.baseStyleState.style = { version: 8, sources: {}, layers: [] }
    act(() => observer.callback())
    expect(mocks.instances).toHaveLength(0)
    document.body.style.overflow = ''
  })

  it('removes completed photo markers and blob URLs when hidden or unmounted', async () => {
    const createURL = vi.fn(() => 'blob:synthetic-thumbnail')
    const revokeURL = vi.fn()
    vi.stubGlobal(
      'URL',
      class extends URL {
        static createObjectURL = createURL
        static revokeObjectURL = revokeURL
      },
    )
    vi.mocked(apiDownload).mockResolvedValue({
      blob: new Blob(['image']),
      filename: 'synthetic.jpg',
      headers: new Headers(),
    })
    client.setQueryData(['activity-photos', 'a1'], [{ id: 'photo-1', lat: 20, lng: 30, thumb_url: '/synthetic-thumb' }])
    const { unmount } = render(view([]))
    const map = mocks.instances[0]
    await act(async () => {
      map.trigger('style.load')
      map.trigger('load')
    })
    expect(mocks.markers).toHaveLength(1)
    expect(createURL).toHaveBeenCalledTimes(1)
    fireEvent.click(screen.getByTitle('Hide photos'))
    expect(mocks.markers[0].remove).toHaveBeenCalledTimes(1)
    expect(revokeURL).toHaveBeenCalledWith('blob:synthetic-thumbnail')
    await act(async () => fireEvent.click(screen.getByTitle('Show photos')))
    expect(mocks.markers).toHaveLength(2)
    unmount()
    expect(mocks.markers[1].remove).toHaveBeenCalledTimes(1)
    expect(revokeURL).toHaveBeenCalledTimes(2)
  })

  describe('photo thumbnail lifetimes', () => {
    function pendingDownload() {
      let complete!: (value: Awaited<ReturnType<typeof apiDownload>>) => void
      const promise = new Promise<Awaited<ReturnType<typeof apiDownload>>>(resolve => {
        complete = resolve
      })
      return {
        promise,
        resolve: () => complete({ blob: new Blob(['image']), filename: 'synthetic.jpg', headers: new Headers() }),
      }
    }

    function seedPhoto(thumbUrl = '/synthetic-thumb') {
      client.setQueryData(['activity-photos', 'a1'], [{ id: 'photo-1', lat: 20, lng: 30, thumb_url: thumbUrl }])
    }

    function stubObjectUrls() {
      const createURL = vi.fn(() => 'blob:synthetic-thumbnail')
      const revokeURL = vi.fn()
      vi.stubGlobal(
        'URL',
        class extends URL {
          static createObjectURL = createURL
          static revokeObjectURL = revokeURL
        },
      )
      return { createURL, revokeURL }
    }

    it('keeps the fullscreen placeholder and does not request an empty thumbnail URL', async () => {
      seedPhoto('')
      render(view([]))
      await act(async () => {
        mocks.instances[0].trigger('style.load')
        mocks.instances[0].trigger('load')
      })
      expect(apiDownload).not.toHaveBeenCalled()
      expect(mocks.markers).toHaveLength(1)
      const marker = mocks.markers[0].element
      expect(marker.style.filter).toBe('')
      expect((marker.firstElementChild as HTMLElement).style.boxShadow).not.toBe('')
      expect(marker.querySelector('img')).toBeNull()
    })

    it.each(['hide', 'unmount'] as const)('ignores a thumbnail completed after %s', async action => {
      const { createURL, revokeURL } = stubObjectUrls()
      const pending = pendingDownload()
      vi.mocked(apiDownload).mockReturnValueOnce(pending.promise)
      seedPhoto()
      const { unmount } = render(view([]))
      await act(async () => {
        mocks.instances[0].trigger('style.load')
        mocks.instances[0].trigger('load')
      })
      expect(apiDownload).toHaveBeenCalledExactlyOnceWith('/synthetic-thumb')
      expect(mocks.markers).toHaveLength(1)
      if (action === 'hide') fireEvent.click(screen.getByTitle('Hide photos'))
      else unmount()
      expect(mocks.markers[0].remove).toHaveBeenCalledTimes(1)

      await act(async () => pending.resolve())
      expect(createURL).not.toHaveBeenCalled()
      expect(revokeURL).not.toHaveBeenCalled()
      expect(mocks.markers[0].element.querySelector('img')).toBeNull()
      if (action === 'hide') unmount()
    })

    it.each(['toggle', 'relist'] as const)('keeps late thumbnails out of the next %s generation', async action => {
      const { createURL, revokeURL } = stubObjectUrls()
      const previous = pendingDownload()
      const current = pendingDownload()
      vi.mocked(apiDownload).mockReturnValueOnce(previous.promise).mockReturnValueOnce(current.promise)
      seedPhoto()
      const { rerender, unmount } = render(view([]))
      await act(async () => {
        mocks.instances[0].trigger('style.load')
        mocks.instances[0].trigger('load')
      })
      if (action === 'toggle') {
        fireEvent.click(screen.getByTitle('Hide photos'))
        fireEvent.click(screen.getByTitle('Show photos'))
      } else {
        await act(async () => {
          seedPhoto('/synthetic-thumb-new')
          rerender(view([]))
        })
      }
      expect(apiDownload).toHaveBeenCalledTimes(2)
      expect(mocks.markers).toHaveLength(2)
      expect(mocks.markers[0].remove).toHaveBeenCalledTimes(1)

      await act(async () => current.resolve())
      expect(createURL).toHaveBeenCalledTimes(1)
      expect(mocks.markers[1].element.querySelector('img')).toHaveAttribute('src', 'blob:synthetic-thumbnail')
      await act(async () => previous.resolve())
      expect(createURL).toHaveBeenCalledTimes(1)
      expect(mocks.markers[0].element.querySelector('img')).toBeNull()
      expect(revokeURL).not.toHaveBeenCalled()

      unmount()
      expect(mocks.markers[1].remove).toHaveBeenCalledTimes(1)
      expect(revokeURL).toHaveBeenCalledExactlyOnceWith('blob:synthetic-thumbnail')
      expect(mocks.markers[1].remove.mock.invocationCallOrder[0]).toBeLessThan(
        mocks.instances[0].remove.mock.invocationCallOrder[0],
      )
    })
  })

  it('keeps base-style and close actions connected through the control surface', () => {
    mocks.baseStyleState.baseLayers = [
      { key: 'streets', name: 'Streets', is_system: true },
      { key: 'terrain', name: 'Terrain', is_system: true },
    ]
    const onClose = vi.fn()
    render(view([], onClose))
    const terrain = screen.getByRole('button', { name: 'Terrain' })
    fireEvent.click(terrain)
    expect(terrain).toHaveClass('bg-accent-DEFAULT')
    expect(screen.getByRole('button', { name: 'Streets' })).not.toHaveClass('bg-accent-DEFAULT')
    fireEvent.click(screen.getByTitle(i18n.t('components.mapFullscreen.closeEsc')))
    expect(onClose).toHaveBeenCalledTimes(1)
    expect(screen.queryByTitle('Hide photos')).not.toBeInTheDocument()
    expect(screen.queryByTitle('Hide summits')).not.toBeInTheDocument()
  })

  it('registers summit handlers once and reads the current geo tags and units', async () => {
    const { rerender } = render(view([summitTag('Synthetic Peak', 1000)]))
    const map = mocks.instances[0]
    expect(map.setMissingStyleImageResolver).toHaveBeenCalledWith(expect.any(Function))

    await act(async () => {
      map.trigger('style.load')
      map.trigger('load')
    })
    expect(map.layers.has(SUMMITS_LAYER)).toBe(true)

    // Base switch → setStyle → style.load: the layer returns, handlers do not multiply.
    mocks.baseStyleState.styleKey = 'offline:light:en'
    await act(async () => {
      rerender(view([summitTag('Synthetic Peak', 1000)]))
    })
    expect(map.setStyle).toHaveBeenCalledTimes(1)
    await act(async () => {
      map.trigger('style.load')
    })
    expect(map.layers.has(SUMMITS_LAYER)).toBe(true)
    expect(map.layerHandlerCount('click', SUMMITS_LAYER)).toBe(1)
    expect(map.layerHandlerCount('mouseenter', SUMMITS_LAYER)).toBe(1)

    // New geo tags and units after mount reach the source and the popup.
    mocks.user.units = 'imperial'
    await act(async () => {
      rerender(view([summitTag('Synthetic Ridge', 2000)]))
    })
    const setData = map.sources.get('fullscreen-summits')?.setData
    const lastData = setData?.mock.calls.at(-1)?.[0] as GeoJSON.FeatureCollection
    expect(lastData.features[0].properties).toMatchObject({ name: 'Synthetic Ridge', kind: 'summit', ele: 2000 })

    map.trigger('click', SUMMITS_LAYER, {
      features: [{ properties: { name: 'Synthetic Ridge', category: 'summit', ele_m: 2000 } }],
      lngLat: { lng: 11.1, lat: 47.1 },
    })
    expect(mocks.popupHtml.at(-1)).toContain('6,562 ft')
  })

  it('shows a summit name from map data with markup as text', async () => {
    render(view([summitTag(MARKUP_NAME, 1000)]))
    const map = mocks.instances[0]
    await act(async () => {
      map.trigger('style.load')
      map.trigger('load')
    })

    map.trigger('click', SUMMITS_LAYER, {
      features: [{ properties: { name: MARKUP_NAME, category: 'summit', ele_m: 1000 } }],
      lngLat: { lng: 11.1, lat: 47.1 },
    })
    expectMarkupNameAsText(mocks.popupHtml.at(-1) ?? '')
  })

  it('keeps hidden summits hidden after a base style switch', async () => {
    const { rerender } = render(view([summitTag('Synthetic Peak', 1000)]))
    const map = mocks.instances[0]
    await act(async () => {
      map.trigger('style.load')
      map.trigger('load')
    })
    await act(async () => {
      fireEvent.click(screen.getByTitle('Hide summits'))
    })
    expect(map.setLayoutProperty).toHaveBeenLastCalledWith(SUMMITS_LAYER, 'visibility', 'none')

    mocks.baseStyleState.styleKey = 'offline:dark:en'
    await act(async () => {
      rerender(view([summitTag('Synthetic Peak', 1000)]))
    })
    map.setLayoutProperty.mockClear()
    await act(async () => {
      map.trigger('style.load')
    })
    const visibility = map.setLayoutProperty.mock.calls.filter(c => c[0] === SUMMITS_LAYER && c[1] === 'visibility')
    expect(visibility.at(-1)?.[2]).toBe('none')
  })

  it('removes the summit popup when the map is torn down', async () => {
    const { unmount } = render(view([summitTag('Synthetic Peak', 1000)]))
    const map = mocks.instances[0]
    await act(async () => {
      map.trigger('style.load')
      map.trigger('load')
    })
    expect(mocks.popups).toHaveLength(1)
    unmount()
    expect(mocks.popups[0].remove).toHaveBeenCalled()
    expect(map.remove).toHaveBeenCalled()
    expect(mocks.teardownOrder).toEqual(['metric', 'map'])
  })
})
