import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import TrackMap from '../TrackMap'
import { apiDownload } from '@/api/client'
import type { ActivityPhoto } from '@/api/activityPhotos'
import type { StreamPoint } from '@/api/types'
import type { ZoomRange } from '@/components/ActivityCharts'
import { i18n } from '@/i18n/i18n'
import { expectMarkupNameAsText, MARKUP_NAME } from '@/test/markupText'

const mapMocks = vi.hoisted(() => {
  const instances: FakeMap[] = []
  const popupSetHtml = vi.fn()
  const markerElements: HTMLElement[] = []
  const removedMapMarkerAdds = vi.fn()
  const baseStyleState = {
    styleKey: 'osm',
    style: { version: 8, sources: {}, layers: [] } as Record<string, unknown> | null,
  }
  class FakeBounds {
    extend = vi.fn(() => this)
  }
  class FakeMap {
    // Style parse state: false while a style set with setStyle is loading.
    style = { _loaded: true }
    sources = new Set<string>()
    sourceData = new Map<string, { data: unknown; setData: ReturnType<typeof vi.fn> }>()
    layers = new Set<string>()
    loadHandlers: Array<() => void> = []
    styleLoadHandlers: Array<() => void> = []
    onceHandlers = new Map<string, Array<() => void>>()
    addControl = vi.fn()
    remove = vi.fn()
    isStyleLoaded = vi.fn(() => false)
    hasImage = vi.fn(() => false)
    setMissingStyleImageResolver = vi.fn()
    addImage = vi.fn()
    fitBounds = vi.fn()
    setStyle = vi.fn(() => {
      this.style = { _loaded: false }
      this.sources.clear()
      this.sourceData.clear()
      this.layers.clear()
    })
    setLayoutProperty = vi.fn()
    setPaintProperty = vi.fn()
    setFilter = vi.fn()
    setFeatureState = vi.fn()
    removeFeatureState = vi.fn()
    getStyle = vi.fn(() => ({ version: 8 }))
    getCanvas = vi.fn(() => ({ style: { cursor: '' } }))
    layerHandlers = new Map<string, Array<(event: unknown) => void>>()
    on = vi.fn((event: string, layerOrCallback: string | (() => void), maybeCallback?: (event: unknown) => void) => {
      if (event === 'load' && typeof layerOrCallback === 'function') this.loadHandlers.push(layerOrCallback)
      if (event === 'style.load' && typeof layerOrCallback === 'function') this.styleLoadHandlers.push(layerOrCallback)
      if (event === 'click' && typeof layerOrCallback === 'string' && maybeCallback) {
        const handlers = this.layerHandlers.get(layerOrCallback) ?? []
        handlers.push(maybeCallback)
        this.layerHandlers.set(layerOrCallback, handlers)
      }
      return this
    })
    once = vi.fn((event: string, callback: () => void) => {
      const handlers = this.onceHandlers.get(event) ?? []
      handlers.push(callback)
      this.onceHandlers.set(event, handlers)
      return this
    })
    off = vi.fn()
    addSource = vi.fn((id: string, spec: { data: unknown }) => {
      if (!this.style._loaded) throw new Error('Style is not done loading.')
      this.sources.add(id)
      const source = {
        data: spec.data,
        tileSize: 512,
        workerOptions: { geojsonVtOptions: { extent: 8192, tolerance: 6 } },
        setData: vi.fn((data: unknown) => {
          source.data = data
        }),
      }
      this.sourceData.set(id, source)
    })
    getSource = vi.fn((id: string) => (this.sources.has(id) ? this.sourceData.get(id) : undefined))
    addLayer = vi.fn((layer: { id: string }) => {
      this.layers.add(layer.id)
    })
    getLayer = vi.fn((id: string) => this.layers.has(id))
    trigger(event: string) {
      if (event === 'style.load') this.style._loaded = true
      if (event === 'load') {
        for (const callback of this.loadHandlers) callback()
      }
      if (event === 'style.load') {
        for (const callback of this.styleLoadHandlers) callback()
      }
      const onceHandlers = this.onceHandlers.get(event) ?? []
      this.onceHandlers.delete(event)
      for (const callback of onceHandlers) callback()
    }
    triggerLayerClick(layer: string, properties: Record<string, unknown>) {
      const handlers = this.layerHandlers.get(layer) ?? []
      for (const callback of handlers) {
        callback({
          features: [{ properties }],
          lngLat: { lng: 11, lat: 47 },
        })
      }
    }
  }
  return { instances, popupSetHtml, markerElements, removedMapMarkerAdds, baseStyleState, FakeMap, FakeBounds }
})

vi.mock('maplibre-gl', () => {
  const api = {
    Map: class extends mapMocks.FakeMap {
      constructor() {
        super()
        mapMocks.instances.push(this)
      }
    },
    Marker: class {
      constructor(options?: { element?: HTMLElement }) {
        if (options?.element) mapMocks.markerElements.push(options.element)
      }
      setLngLat = vi.fn(() => this)
      setPopup = vi.fn(() => this)
      addTo = vi.fn((map: InstanceType<typeof mapMocks.FakeMap>) => {
        if (map.remove.mock.calls.length > 0) mapMocks.removedMapMarkerAdds(map)
        return this
      })
      remove = vi.fn()
    },
    Popup: class {
      setLngLat = vi.fn(() => this)
      setHTML = mapMocks.popupSetHtml.mockImplementation(() => this)
      addTo = vi.fn(() => this)
      remove = vi.fn()
    },
    NavigationControl: class {},
    LngLatBounds: mapMocks.FakeBounds,
  }
  return { ...api, default: api }
})

vi.mock('@/api/activityPhotos', () => ({
  listActivityPhotos: vi.fn(async () => []),
}))

vi.mock('@/api/client', () => ({
  apiDownload: vi.fn(),
}))

vi.mock('@/api/trainingZones', () => ({
  fetchTrainingZones: vi.fn(async () => ({ sports: [] })),
}))

vi.mock('@/api/settings', () => ({
  getHeatmapSettings: vi.fn(async () => ({ teleport_filter_activity: false })),
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'en', units: 'imperial' }),
}))

vi.mock('@/hooks/useBaseMapStyle', () => ({
  useBaseMapStyle: () => ({
    style: mapMocks.baseStyleState.style,
    styleKey: mapMocks.baseStyleState.styleKey,
    layerKey: mapMocks.baseStyleState.styleKey.split(':')[0],
    layer: null,
    isLoading: false,
    isFallbackActive: false,
    baseLayers: [],
    overlays: [],
    disabled: [],
  }),
}))

const streams: StreamPoint[] = [
  { time: '2026-01-01T00:00:00Z', lat: 47.0, lng: 11.0, distance_m: 0 },
  { time: '2026-01-01T00:01:00Z', lat: 47.1, lng: 11.1, distance_m: 1000 },
  { time: '2026-01-01T00:02:00Z', lat: 47.2, lng: 11.2, distance_m: 2000 },
  { time: '2026-01-01T00:03:00Z', lat: 47.3, lng: 11.3, distance_m: 3000 },
]

function renderTrackMap(zoomRange: ZoomRange | null, hasGps = true) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  return render(
    <QueryClientProvider client={client}>
      <TrackMap
        streams={streams}
        hoverIndex={null}
        sportColor="#f97316"
        sportType="running"
        hasGps={hasGps}
        zoomRange={zoomRange}
        onMaximize={vi.fn()}
      />
    </QueryClientProvider>,
  )
}

describe('TrackMap chart zoom coupling', () => {
  beforeEach(async () => {
    mapMocks.baseStyleState.styleKey = 'osm'
    mapMocks.baseStyleState.style = { version: 8, sources: {}, layers: [] }
    await i18n.changeLanguage('de')
  })

  it('fits the selected chart range even when MapLibre reports isStyleLoaded=false after load', async () => {
    vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue(null)
    mapMocks.instances.length = 0
    const { rerender } = renderTrackMap(null)
    const map = mapMocks.instances[0]

    await act(async () => {
      map.trigger('load')
    })
    map.fitBounds.mockClear()

    const zoomRange: ZoomRange = {
      startIdx: 1,
      endIdx: 2,
      startKm: 1,
      endKm: 2,
      startPct: 25,
      endPct: 50,
    }

    await act(async () => {
      rerender(
        <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
          <TrackMap
            streams={streams}
            hoverIndex={null}
            sportColor="#f97316"
            sportType="running"
            hasGps
            zoomRange={zoomRange}
            onMaximize={vi.fn()}
          />
        </QueryClientProvider>,
      )
    })

    expect(map.fitBounds).toHaveBeenCalledTimes(1)
    expect(map.setLayoutProperty).toHaveBeenCalledWith('highlight-line', 'visibility', 'visible')
  })

  it.each(['source', 'layer'] as const)('restores a missing chart highlight %s independently', async missing => {
    vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue(null)
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const view = (zoomRange: ZoomRange | null) => (
      <QueryClientProvider client={client}>
        <TrackMap
          streams={streams}
          hoverIndex={null}
          sportColor="#f97316"
          sportType="running"
          hasGps
          zoomRange={zoomRange}
          onMaximize={vi.fn()}
        />
      </QueryClientProvider>
    )
    const { rerender } = render(view(null))
    const map = mapMocks.instances.at(-1)!
    await act(async () => {
      map.trigger('load')
    })
    map.addSource.mockClear()
    map.addLayer.mockClear()
    if (missing === 'source') map.sources.delete('highlight')
    else map.layers.delete('highlight-line')
    rerender(view({ startIdx: 1, endIdx: 2, startKm: 1, endKm: 2, startPct: 25, endPct: 50 }))
    expect(map.addSource.mock.calls.filter(([id]) => id === 'highlight')).toHaveLength(missing === 'source' ? 1 : 0)
    expect(map.addLayer.mock.calls.filter(([layer]) => layer.id === 'highlight-line')).toHaveLength(
      missing === 'layer' ? 1 : 0,
    )
    expect(map.sourceData.get('highlight')?.data).toMatchObject({
      geometry: {
        coordinates: [
          [11.1, 47.1],
          [11.2, 47.2],
        ],
      },
    })
    expect(map.setLayoutProperty).toHaveBeenLastCalledWith('highlight-line', 'visibility', 'visible')
  })

  it('localizes no-GPS fallback messages in English', async () => {
    await i18n.changeLanguage('en')

    renderTrackMap(null, false)

    expect(screen.getByText('No GPS data')).toBeInTheDocument()
    expect(screen.queryByText('Keine GPS-Daten')).not.toBeInTheDocument()
  })

  it('formats summary POI popup distance and elevation with selected user units', async () => {
    await i18n.changeLanguage('en')
    vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue(null)
    mapMocks.instances.length = 0
    mapMocks.popupSetHtml.mockClear()

    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <TrackMap
          streams={streams}
          hoverIndex={null}
          sportColor="#f97316"
          sportType="running"
          hasGps
          zoomRange={null}
          onMaximize={vi.fn()}
          highlightedPois={[
            {
              id: 'poi-1',
              category: 'summit',
              name: 'Example summit',
              lat: 47.1,
              lng: 11.1,
              trackPos: null,
              distM: 1609.344,
              eleM: 100,
            },
          ]}
        />
      </QueryClientProvider>,
    )
    const map = mapMocks.instances[0]

    await act(async () => {
      map.trigger('load')
    })

    map.triggerLayerClick('activity-track-summary-summits-layer', {
      name: 'Example summit',
      label: 'Summit',
      distM: 1609.344,
      eleM: 100,
    })

    const popupHtml = mapMocks.popupSetHtml.mock.calls.at(-1)?.[0] as string
    expect(popupHtml).toContain('328 ft')
    expect(popupHtml).toContain('1.0 mi')
    expect(popupHtml).not.toContain('100 m')
    expect(popupHtml).not.toContain('1,609 m')
  })

  it('re-adds track and summary POI overlays after a base style switch', async () => {
    vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue(null)
    mapMocks.instances.length = 0
    const summaryPois = [
      {
        id: 'poi-1',
        category: 'summit' as const,
        name: 'Example summit',
        lat: 47.1,
        lng: 11.1,
        trackPos: null,
        distM: 1609.344,
        eleM: 100,
      },
    ]
    const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
    const { rerender } = render(
      <QueryClientProvider client={client}>
        <TrackMap
          streams={streams}
          hoverIndex={null}
          sportColor="#f97316"
          sportType="running"
          hasGps
          zoomRange={null}
          onMaximize={vi.fn()}
          highlightedPois={summaryPois}
        />
      </QueryClientProvider>,
    )
    const map = mapMocks.instances[0]

    await act(async () => {
      map.trigger('load')
    })
    expect(map.layers.has('track-line')).toBe(true)
    expect(map.layers.has('highlight-line')).toBe(true)
    expect(map.layers.has('activity-track-summary-pois-layer')).toBe(true)

    mapMocks.baseStyleState.styleKey = 'offline:dark:en'
    mapMocks.baseStyleState.style = { version: 8, sources: {}, layers: [] }

    await act(async () => {
      rerender(
        <QueryClientProvider client={client}>
          <TrackMap
            streams={streams}
            hoverIndex={null}
            sportColor="#f97316"
            sportType="running"
            hasGps
            zoomRange={null}
            onMaximize={vi.fn()}
            highlightedPois={summaryPois}
          />
        </QueryClientProvider>,
      )
    })

    expect(map.setStyle).toHaveBeenCalledTimes(1)
    expect(map.layers.has('track-line')).toBe(false)
    expect(map.layers.has('activity-track-summary-pois-layer')).toBe(false)

    // A summit hover while the new style is still loading must not touch it.
    await act(async () => {
      rerender(
        <QueryClientProvider client={client}>
          <TrackMap
            streams={streams}
            hoverIndex={null}
            sportColor="#f97316"
            sportType="running"
            hasGps
            zoomRange={null}
            onMaximize={vi.fn()}
            highlightedPois={summaryPois}
            highlightedPoiHoverKind="summit"
          />
        </QueryClientProvider>,
      )
    })
    expect(map.layers.has('activity-track-summary-pois-layer')).toBe(false)

    await act(async () => {
      map.trigger('style.load')
    })

    expect(map.layers.has('track-line')).toBe(true)
    // Short, separately colored lines must survive tiling in the new source as well.
    expect(map.sourceData.get('track')).toMatchObject({ workerOptions: { geojsonVtOptions: { tolerance: 0 } } })
    expect(map.layers.has('highlight-line')).toBe(true)
    expect(map.layers.has('activity-track-summary-pois-layer')).toBe(true)
  })

  it('keeps hidden summits hidden after a base style switch and uses the shared marker images', async () => {
    await i18n.changeLanguage('en')
    vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue(null)
    mapMocks.instances.length = 0
    const summaryPois = [
      {
        id: 'poi-1',
        category: 'pass' as const,
        name: 'Synthetic Pass',
        lat: 47.1,
        lng: 11.1,
        trackPos: null,
        distM: 1000,
        eleM: 2000,
      },
    ]
    const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
    const view = () => (
      <QueryClientProvider client={client}>
        <TrackMap
          streams={streams}
          hoverIndex={null}
          sportColor="#f97316"
          sportType="running"
          hasGps
          zoomRange={null}
          onMaximize={vi.fn()}
          highlightedPois={summaryPois}
        />
      </QueryClientProvider>
    )
    const { rerender } = render(view())
    const map = mapMocks.instances[0]
    expect(map.setMissingStyleImageResolver).toHaveBeenCalledWith(expect.any(Function))

    await act(async () => {
      map.trigger('load')
    })
    const summitLayer = map.addLayer.mock.calls
      .map(call => call[0] as { id: string; layout?: Record<string, unknown> })
      .find(layer => layer.id === 'activity-track-summary-summits-layer')
    expect(JSON.stringify(summitLayer?.layout?.['icon-image'])).toContain('pass-visited')

    await act(async () => {
      fireEvent.click(screen.getByTitle('Hide summits'))
    })
    expect(map.setLayoutProperty).toHaveBeenLastCalledWith('activity-track-summary-summits-layer', 'visibility', 'none')

    mapMocks.baseStyleState.styleKey = 'offline:light:en'
    mapMocks.baseStyleState.style = { version: 8, sources: {}, layers: [] }
    await act(async () => {
      rerender(view())
    })
    expect(map.setStyle).toHaveBeenCalledTimes(1)
    map.setLayoutProperty.mockClear()

    await act(async () => {
      map.trigger('style.load')
    })
    expect(map.layers.has('activity-track-summary-summits-layer')).toBe(true)
    const visibilityCalls = map.setLayoutProperty.mock.calls.filter(
      call => call[0] === 'activity-track-summary-summits-layer' && call[1] === 'visibility',
    )
    expect(visibilityCalls.at(-1)?.[2]).toBe('none')
  })
})

describe('TrackMap popup text', () => {
  beforeEach(async () => {
    mapMocks.baseStyleState.styleKey = 'osm'
    mapMocks.baseStyleState.style = { version: 8, sources: {}, layers: [] }
    await i18n.changeLanguage('en')
    vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue(null)
    mapMocks.instances.length = 0
    mapMocks.popupSetHtml.mockClear()
  })

  async function loadedMap() {
    renderTrackMap(null)
    const map = mapMocks.instances[0]
    await act(async () => {
      map.trigger('load')
    })
    return map
  }

  it('shows a stop name with markup as text', async () => {
    const map = await loadedMap()
    map.triggerLayerClick('activity-pois-layer', { name: MARKUP_NAME, duration_min: 20, poi_type: 'cafe' })
    expectMarkupNameAsText(mapMocks.popupSetHtml.mock.calls.at(-1)?.[0] as string)
  })

  it('shows a place name with markup as text', async () => {
    const map = await loadedMap()
    map.triggerLayerClick('activity-gastronomy-layer', { name: MARKUP_NAME, duration_min: 20, poi_type: 'cafe' })
    expectMarkupNameAsText(mapMocks.popupSetHtml.mock.calls.at(-1)?.[0] as string)
  })

  it('shows a place type with markup as text', async () => {
    const map = await loadedMap()
    map.triggerLayerClick('activity-gastronomy-layer', {
      name: 'Example cafe',
      duration_min: null,
      poi_type: MARKUP_NAME,
    })
    expectMarkupNameAsText(mapMocks.popupSetHtml.mock.calls.at(-1)?.[0] as string)
  })

  it('shows the location name of an activity without GPS with markup as text', async () => {
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <TrackMap
          streams={streams}
          hoverIndex={null}
          sportColor="#f97316"
          sportType="running"
          hasGps={false}
          zoomRange={null}
          onMaximize={vi.fn()}
          locationPin={{ lat: 47.1, lng: 11.1, name: MARKUP_NAME, color: '#3b82f6' }}
        />
      </QueryClientProvider>,
    )

    await vi.waitFor(() => expect(mapMocks.popupSetHtml).toHaveBeenCalled())
    expectMarkupNameAsText(mapMocks.popupSetHtml.mock.calls.at(-1)?.[0] as string)
  })

  it('draws the location pin of a stored color that is not a hex color in the default color', async () => {
    mapMocks.markerElements.length = 0
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <TrackMap
          streams={streams}
          hoverIndex={null}
          sportColor="#f97316"
          sportType="running"
          hasGps={false}
          zoomRange={null}
          onMaximize={vi.fn()}
          locationPin={{
            lat: 47.1,
            lng: 11.1,
            name: 'Example place',
            color: 'red;background-image:url(https://example.invalid/x)',
          }}
        />
      </QueryClientProvider>,
    )

    await vi.waitFor(() => expect(mapMocks.markerElements).toHaveLength(1))
    const pin = mapMocks.markerElements[0]
    expect(pin.getAttribute('style')).not.toContain('example.invalid')
    expect(pin.style.backgroundImage).toBe('')
    expect(pin.style.backgroundColor).toBe('rgb(99, 102, 241)')
  })
})

describe('TrackMap photo download lifetime', () => {
  const OriginalURL = URL
  const createObjectURL = vi.fn(() => 'blob:track-photo')
  const revokeObjectURL = vi.fn()
  const photo: ActivityPhoto = {
    id: 'photo-test',
    user_id: 'user-test',
    activity_id: 'activity-test',
    original_filename: 'synthetic.jpg',
    content_type: 'image/jpeg',
    file_size_bytes: 1,
    created_at: '2026-01-01T00:00:00Z',
    lat: 30,
    lng: 12,
    thumb_url: '/photos/test/thumb',
    card_url: '/photos/test/card',
    preview_url: '/photos/test/preview',
    full_url: '/photos/test/full',
  }
  beforeEach(async () => {
    await i18n.changeLanguage('en')
    mapMocks.baseStyleState.styleKey = 'osm'
    mapMocks.baseStyleState.style = { version: 8, sources: {}, layers: [] }
    mapMocks.markerElements.length = 0
    vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue(null)
    vi.mocked(apiDownload).mockReset()
    mapMocks.removedMapMarkerAdds.mockClear()
    createObjectURL.mockClear()
    revokeObjectURL.mockClear()
    vi.stubGlobal(
      'URL',
      class extends OriginalURL {
        static createObjectURL = createObjectURL
        static revokeObjectURL = revokeObjectURL
      },
    )
  })
  afterEach(() => {
    cleanup()
    vi.unstubAllGlobals()
  })

  function photoView(firstPhoto = photo) {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    client.setQueryData(['activity-photos', 'activity-test'], [firstPhoto])
    client.setQueryData(
      ['activity-photos', 'activity-next'],
      [{ ...photo, id: 'photo-next', activity_id: 'activity-next' }],
    )
    return (hasTrack = true, activityId = 'activity-test') => (
      <QueryClientProvider client={client}>
        <TrackMap
          activityId={activityId}
          streams={hasTrack ? streams : []}
          hoverIndex={null}
          sportColor="#f97316"
          sportType="running"
          hasGps={hasTrack}
          zoomRange={null}
          onMaximize={vi.fn()}
        />
      </QueryClientProvider>
    )
  }

  it('keeps the detail thumbnail styling and existing empty thumbnail request', async () => {
    vi.mocked(apiDownload).mockResolvedValue({ blob: new Blob(['image']), headers: new Headers() })
    render(photoView({ ...photo, thumb_url: '' })())
    const map = mapMocks.instances.at(-1)!
    await act(async () => map.trigger('load'))
    expect(apiDownload).toHaveBeenCalledExactlyOnceWith('')
    const marker = mapMocks.markerElements.at(-1)!
    expect(marker.style.filter).toContain('drop-shadow')
    expect(marker.querySelector('img')).not.toBeNull()
    expect(marker.querySelector('img')?.style.display).toBe('')
  })

  it.each(['unmount', 'hide', 'track removal'])('discards a thumbnail finishing after %s', async action => {
    let finish!: (value: Awaited<ReturnType<typeof apiDownload>>) => void
    vi.mocked(apiDownload).mockReturnValueOnce(
      new Promise(resolve => {
        finish = resolve
      }),
    )
    const view = photoView()
    const { unmount, rerender } = render(view())
    const map = mapMocks.instances.at(-1)!
    await act(async () => {
      map.trigger('load')
    })
    expect(apiDownload).toHaveBeenCalledWith(photo.thumb_url)
    const element = mapMocks.markerElements.at(-1)!
    if (action === 'unmount') unmount()
    else if (action === 'hide') fireEvent.click(screen.getByTitle('Hide photos'))
    else rerender(view(false))
    await act(async () => {
      finish({ blob: new Blob(['image']), headers: new Headers() })
    })
    expect(createObjectURL).not.toHaveBeenCalled()
    expect(element.querySelector('img')).toBeNull()
  })

  it.each(['track removal', 'style removal'])(
    'does not mount new photos after the map is removed by %s',
    async action => {
      vi.mocked(apiDownload).mockResolvedValue({ blob: new Blob(['image']), headers: new Headers() })
      const view = photoView()
      const { rerender } = render(view())
      const map = mapMocks.instances.at(-1)!
      await act(async () => {
        map.trigger('load')
      })
      expect(apiDownload).toHaveBeenCalledTimes(1)

      if (action === 'style removal') mapMocks.baseStyleState.style = null
      rerender(view(action !== 'track removal', 'activity-next'))

      expect(map.remove).toHaveBeenCalledTimes(1)
      expect(mapMocks.removedMapMarkerAdds).not.toHaveBeenCalled()
      expect(apiDownload).toHaveBeenCalledTimes(1)
    },
  )

  it('keeps new thumbnails alive when a superseded request finishes and revokes each active URL once', async () => {
    let finishOld!: (value: Awaited<ReturnType<typeof apiDownload>>) => void
    vi.mocked(apiDownload)
      .mockReturnValueOnce(
        new Promise(resolve => {
          finishOld = resolve
        }),
      )
      .mockResolvedValueOnce({ blob: new Blob(['new image']), headers: new Headers() })
    const { unmount } = render(photoView()())
    const map = mapMocks.instances.at(-1)!
    await act(async () => {
      map.trigger('load')
    })
    fireEvent.click(screen.getByTitle('Hide photos'))
    await act(async () => {
      fireEvent.click(screen.getByTitle('Show photos'))
    })
    expect(createObjectURL).toHaveBeenCalledTimes(1)
    const activeElement = mapMocks.markerElements.at(-1)!
    expect(activeElement.querySelector('img')).toHaveAttribute('src', 'blob:track-photo')
    await act(async () => {
      finishOld({ blob: new Blob(['old image']), headers: new Headers() })
    })
    expect(createObjectURL).toHaveBeenCalledTimes(1)
    expect(revokeObjectURL).not.toHaveBeenCalled()
    unmount()
    expect(revokeObjectURL).toHaveBeenCalledExactlyOnceWith('blob:track-photo')
  })
})

describe('TrackMap range resampling', () => {
  it('unions the selected overflow groups independently of the rainbow scale overlay', async () => {
    vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue(null)
    mapMocks.baseStyleState.styleKey = 'osm'
    mapMocks.baseStyleState.style = { version: 8, sources: {}, layers: [] }
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const track: StreamPoint[] = Array.from({ length: 5 }, (_, i) => ({
      time: `2026-01-01T00:00:0${i}Z`,
      lng: 12,
      lat: 30 + i * 0.0002,
    }))
    const ranges = { from: 0, to: 999 }
    const view = (kind: 'surface' | 'highway', scale: 'vf' | null) => (
      <QueryClientProvider client={client}>
        <TrackMap
          streams={track}
          hoverIndex={null}
          sportColor="#f97316"
          sportType="running"
          hasGps
          zoomRange={null}
          onMaximize={vi.fn()}
          surfaceHighlight={{
            kind,
            key: '__other__',
            overflowRawTypes: kind === 'surface' ? ['natural', 'coarseGravel'] : ['track', 'path'],
          }}
          surfaceRanges={{ dirt: [ranges], asphalt: [ranges], gravel: [ranges], ground: [ranges] }}
          highwayRanges={{ track: [{ from: 2, to: 3 }], residential: [ranges], path: [{ from: 0, to: 1 }] }}
          scaleHighlight={scale}
          scaleRanges={{ K1: [ranges], unknown: [ranges] }}
        />
      </QueryClientProvider>
    )
    const { rerender } = render(view('surface', 'vf'))
    const map = mapMocks.instances.at(-1)!
    await act(async () => map.trigger('load'))
    const features = (id: string) => {
      const data = map.sourceData.get(id)?.data
      if (!data) throw new Error(`Missing map source ${id}`)
      return (data as GeoJSON.FeatureCollection<GeoJSON.LineString>).features
    }
    const surface = () => features('activity-track-summary-surface-highlight-source')
    const rainbow = () => features('activity-scale-highlight-source')
    expect(surface().map(feature => feature.properties)).toEqual(Array(3).fill({ kind: 'surface', key: '__other__' }))
    expect(rainbow().map(feature => feature.properties)).toEqual([
      { level: 'K1', color: '#eab308' },
      { level: 'unknown', color: '#7f1d1d' },
    ])

    rerender(view('highway', null))
    expect(surface().map(feature => feature.properties)).toEqual(Array(2).fill({ kind: 'highway', key: '__other__' }))
    expect(surface()[0].geometry.coordinates[0][1]).toBeGreaterThan(surface()[1].geometry.coordinates[0][1])
    expect(rainbow()).toEqual([])
  })

  it.each([undefined, null, 25])('keeps API range indices aligned at spacing %s', async spacing => {
    vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue(null)
    mapMocks.baseStyleState.styleKey = 'osm'
    mapMocks.baseStyleState.style = { version: 8, sources: {}, layers: [] }
    const coords: [number, number][] = [
      [12, 30],
      [12, 30],
      [12, 30.0002],
      [12, 30.0004],
    ]
    const track: StreamPoint[] = coords.map(([lng, lat], index) => ({
      time: `2026-01-01T00:00:0${index}Z`,
      lng,
      lat,
    }))
    track.splice(2, 0, { time: '2026-01-01T00:00:02Z', lat: null, lng: null })
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <TrackMap
          streams={track}
          hoverIndex={null}
          sportColor="#f97316"
          sportType="running"
          hasGps
          zoomRange={null}
          onMaximize={vi.fn()}
          resampleSpacingM={spacing}
          surfaceHighlight={{ kind: 'highway', key: 'path' }}
          highwayRanges={{ path: [{ from: 0, to: 999 }] }}
        />
      </QueryClientProvider>,
    )
    const map = mapMocks.instances.at(-1)!
    await act(async () => {
      map.trigger('load')
    })
    const expectedLatitudes = spacing === 25 ? [30, 30.0004] : [30, 30.0001, 30.0002, 30.0003, 30.0004]
    const data = map.sourceData.get('activity-track-summary-surface-highlight-source')
      ?.data as GeoJSON.FeatureCollection<GeoJSON.LineString>
    expect(data).toMatchObject({
      type: 'FeatureCollection',
      features: [
        {
          type: 'Feature',
          properties: { kind: 'highway', key: 'path' },
          geometry: { type: 'LineString' },
        },
      ],
    })
    const sampled = data.features[0].geometry.coordinates
    expect(sampled).toHaveLength(expectedLatitudes.length)
    sampled.forEach(([lng, lat], index) => {
      expect(lng).toBe(12)
      expect(lat).toBeCloseTo(expectedLatitudes[index], 8)
    })
  })
})
