import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { SummitVisit } from '@/api/summits'
import { i18n } from '@/i18n/i18n'
import SummitMap from './SummitMap'
import SummitMapFullscreen from './SummitMapFullscreen'
import {
  SUMMIT_COLLECTION_SOURCE,
  SUMMIT_POINT_LAYER,
  SUMMIT_SELECTED_SOURCE,
  summitKey,
  type SummitFeatureCollection,
} from './summitClusterLayers'

const mocks = vi.hoisted(() => {
  type Handler = (event: unknown) => void
  const instances: FakeMap[] = []
  const baseStyleState = {
    styleKey: 'osm',
    style: { version: 8, sources: {}, layers: [] } as Record<string, unknown> | null,
  }
  const collection = { entries: [] as unknown[] }
  class FakeMap {
    options: Record<string, unknown> = {}
    sources = new Map<string, { setData: ReturnType<typeof vi.fn>; options: Record<string, unknown> }>()
    layers = new Set<string>()
    handlers: Array<{ event: string; layer?: string; cb: Handler }> = []
    addControl = vi.fn()
    remove = vi.fn()
    resize = vi.fn()
    fitBounds = vi.fn()
    setCenter = vi.fn()
    setZoom = vi.fn()
    getZoom = vi.fn(() => 14.2)
    flyTo = vi.fn()
    easeTo = vi.fn()
    hasImage = vi.fn(() => false)
    setMissingStyleImageResolver = vi.fn()
    addImage = vi.fn()
    isStyleLoaded = vi.fn(() => false)
    loaded = vi.fn(() => false)
    setStyle = vi.fn(() => {
      this.sources.clear()
      this.layers.clear()
    })
    getCanvas = vi.fn(() => ({ style: { cursor: '' } }))
    on = vi.fn((event: string, layerOrCb: string | Handler, maybeCb?: Handler) => {
      if (typeof layerOrCb === 'function') this.handlers.push({ event, cb: layerOrCb })
      else if (maybeCb) this.handlers.push({ event, layer: layerOrCb, cb: maybeCb })
      return this
    })
    off = vi.fn((event: string, layerOrCb: string | Handler, maybeCb?: Handler) => {
      const layer = typeof layerOrCb === 'string' ? layerOrCb : undefined
      const cb = typeof layerOrCb === 'function' ? layerOrCb : maybeCb
      this.handlers = this.handlers.filter(h => !(h.event === event && h.layer === layer && h.cb === cb))
      return this
    })
    addSource = vi.fn((id: string, options: Record<string, unknown>) => {
      this.sources.set(id, { setData: vi.fn(), options })
    })
    getSource = vi.fn((id: string) => this.sources.get(id))
    addLayer = vi.fn((layer: { id: string }) => {
      this.layers.add(layer.id)
    })
    getLayer = vi.fn((id: string) => (this.layers.has(id) ? { id } : undefined))
    trigger(event: string, layer?: string, payload: unknown = {}) {
      for (const h of this.handlers) if (h.event === event && h.layer === layer) h.cb(payload)
    }
  }
  return { instances, baseStyleState, collection, FakeMap }
})

vi.mock('maplibre-gl', () => {
  const api = {
    Map: class extends mocks.FakeMap {
      constructor(options: Record<string, unknown>) {
        super()
        this.options = options
        mocks.instances.push(this)
      }
    },
    NavigationControl: class {},
    LngLatBounds: class {
      extend = vi.fn(() => this)
    },
  }
  return { ...api, default: api }
})

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))
vi.mock('@/hooks/useEscapeKey', () => ({ useEscapeKey: vi.fn() }))
vi.mock('@/hooks/useSummitActivities', () => ({ useSummitActivities: () => ({ data: [{}] }) }))
vi.mock('./SummitActivityList', () => ({ default: () => null }))
vi.mock('@/hooks/useSummitCollection', () => ({
  // Applies the elevation class like the server-side filter does.
  useSummitCollection: ({ elevClass }: { elevClass: { min: number | null } }) => ({
    displaySummits:
      elevClass.min == null
        ? mocks.collection.entries
        : (mocks.collection.entries as Array<{ elevation_m: number }>).filter(
            s => s.elevation_m >= (elevClass.min ?? 0),
          ),
    availableCountries: [],
    availableYears: [],
  }),
}))
vi.mock('@/hooks/useBaseMapStyle', () => ({
  useBaseMapStyle: () => ({ style: mocks.baseStyleState.style, styleKey: mocks.baseStyleState.styleKey }),
}))

function entry(name: string, osmId: number, overrides: Partial<SummitVisit> = {}): SummitVisit {
  return {
    osm_type: 'N',
    osm_id: osmId,
    category: 'summit',
    subtype: 'peak',
    name,
    elevation_m: 1500,
    visit_count: 1,
    first_visit: '2026-05-01T00:00:00Z',
    last_visit: '2026-05-01T00:00:00Z',
    lat: 47 + osmId / 100,
    lng: 11 + osmId / 100,
    country_codes: [],
    ...overrides,
  }
}

const peakA = entry('Synthetic Peak A', 1)
const peakB = entry('Synthetic Peak B', 2)
const highPeak = entry('Synthetic High Peak', 3, { elevation_m: 3200 })
const roadPass = entry('Synthetic Road Pass', 4, { category: 'pass', subtype: 'road' })

function currentMap() {
  return mocks.instances[mocks.instances.length - 1]
}

const allEntries = [peakA, peakB, highPeak, roadPass]

/** Names drawn by one of the summit sources (latest data). */
function drawn(map: InstanceType<typeof mocks.FakeMap>, id = SUMMIT_COLLECTION_SOURCE): string[] {
  const source = map.sources.get(id)!
  const calls = source.setData.mock.calls
  const data = (calls.length > 0 ? calls[calls.length - 1][0] : source.options.data) as SummitFeatureCollection
  const byKey = new Map(allEntries.map(s => [summitKey(s), s.name]))
  return data.features.map(f => byKey.get(f.properties.key) ?? '?')
}

beforeEach(async () => {
  await i18n.changeLanguage('en')
  mocks.instances.length = 0
  mocks.baseStyleState.styleKey = 'osm'
  mocks.baseStyleState.style = { version: 8, sources: {}, layers: [] }
  mocks.collection.entries = [peakA, peakB]
  vi.stubGlobal(
    'ResizeObserver',
    class {
      observe = vi.fn()
      disconnect = vi.fn()
    },
  )
  vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(800)
  vi.spyOn(HTMLElement.prototype, 'clientHeight', 'get').mockReturnValue(600)
})

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('SummitMap clustered markers', () => {
  it('draws the summits as clustered layers and selects through a marker click', () => {
    const onSelect = vi.fn()
    render(<SummitMap summits={[peakA, peakB]} onSelectSummit={onSelect} onMaximize={vi.fn()} />)
    const map = currentMap()
    act(() => map.trigger('style.load'))

    expect(map.sources.get(SUMMIT_COLLECTION_SOURCE)?.options).toMatchObject({ cluster: true })
    expect(map.layers.has(SUMMIT_POINT_LAYER)).toBe(true)

    map.trigger('click', SUMMIT_POINT_LAYER, { features: [{ properties: { key: summitKey(peakB) } }] })
    expect(onSelect).toHaveBeenCalledWith(peakB, 14.2)
  })

  it('marks the selected summit and centers it without changing the zoom', () => {
    const props = { summits: [peakA, peakB], onSelectSummit: vi.fn(), onMaximize: vi.fn() }
    const { rerender } = render(<SummitMap {...props} />)
    const map = currentMap()
    act(() => map.trigger('style.load'))
    expect(drawn(map)).toEqual([peakA.name, peakB.name])
    expect(drawn(map, SUMMIT_SELECTED_SOURCE)).toEqual([])

    rerender(<SummitMap {...props} selectedSummit={peakA} />)
    expect(drawn(map)).toEqual([peakB.name])
    expect(drawn(map, SUMMIT_SELECTED_SOURCE)).toEqual([peakA.name])
    expect(map.easeTo.mock.calls).toEqual([[{ center: [peakA.lng, peakA.lat] }]])
    expect(map.flyTo).not.toHaveBeenCalled()
  })

  it('fits the view to all summits once the map has loaded', () => {
    render(<SummitMap summits={[peakA, peakB]} onSelectSummit={vi.fn()} onMaximize={vi.fn()} />)
    const map = currentMap()
    act(() => map.trigger('load'))
    expect(map.fitBounds).toHaveBeenCalledTimes(1)
  })

  it('re-adds the layers after a base map change', () => {
    const props = { summits: [peakA, peakB], onSelectSummit: vi.fn(), onMaximize: vi.fn() }
    const { rerender } = render(<SummitMap {...props} />)
    const map = currentMap()
    act(() => map.trigger('style.load'))

    mocks.baseStyleState.styleKey = 'other'
    mocks.baseStyleState.style = { version: 8, sources: {}, layers: [] }
    rerender(<SummitMap {...props} />)
    expect(map.setStyle).toHaveBeenCalledTimes(1)
    expect(map.layers.size).toBe(0)

    act(() => map.trigger('style.load'))
    expect(map.layers.has(SUMMIT_POINT_LAYER)).toBe(true)
    expect(drawn(map)).toEqual([peakA.name, peakB.name])
    expect(map.setMissingStyleImageResolver).toHaveBeenCalledTimes(1)
  })

  it('clears the image resolver and detaches its handlers on unmount', () => {
    const { unmount } = render(<SummitMap summits={[peakA]} onSelectSummit={vi.fn()} onMaximize={vi.fn()} />)
    const map = currentMap()
    expect(map.handlers.some(h => h.layer === SUMMIT_POINT_LAYER)).toBe(true)
    unmount()
    expect(map.setMissingStyleImageResolver).toHaveBeenLastCalledWith(null)
    expect(map.handlers.filter(h => h.layer !== undefined || h.event === 'style.load')).toEqual([])
    expect(map.remove).toHaveBeenCalled()
  })
})

describe('SummitMapFullscreen clustered markers', () => {
  it('selects a summit through a marker click and marks it on the map', () => {
    render(<SummitMapFullscreen onClose={vi.fn()} />)
    const map = currentMap()
    act(() => map.trigger('style.load'))
    expect(drawn(map, SUMMIT_SELECTED_SOURCE)).toEqual([])

    act(() => map.trigger('click', SUMMIT_POINT_LAYER, { features: [{ properties: { key: summitKey(peakA) } }] }))
    expect(drawn(map)).toEqual([peakB.name])
    expect(drawn(map, SUMMIT_SELECTED_SOURCE)).toEqual([peakA.name])
    // Only the center: a zoom would also change the level on the way.
    expect(map.easeTo.mock.calls).toEqual([[{ center: [peakA.lng, peakA.lat] }]])
    expect(map.flyTo).not.toHaveBeenCalled()
  })

  it('opens close to a summit that is already selected, also when the base map loads late', () => {
    const style = mocks.baseStyleState.style
    mocks.baseStyleState.style = null
    const { rerender } = render(<SummitMapFullscreen initialSelected={peakA} onClose={vi.fn()} />)
    expect(mocks.instances).toHaveLength(0)
    mocks.baseStyleState.style = style
    rerender(<SummitMapFullscreen initialSelected={peakA} onClose={vi.fn()} />)
    expect(currentMap().options).toMatchObject({ center: [peakA.lng, peakA.lat], zoom: 12 })
    expect(currentMap().flyTo).not.toHaveBeenCalled()
    expect(currentMap().easeTo).not.toHaveBeenCalled()
  })

  it('opens at a selected summit with the zoom it is given', () => {
    render(<SummitMapFullscreen initialSelected={peakA} initialCamera={{ zoom: 14.2 }} onClose={vi.fn()} />)
    expect(currentMap().options).toMatchObject({ center: [peakA.lng, peakA.lat], zoom: 14.2 })
  })

  it('redraws the markers when the elevation class or the pass toggle changes', () => {
    mocks.collection.entries = allEntries
    const { rerender } = render(<SummitMapFullscreen onClose={vi.fn()} />)
    const map = currentMap()
    act(() => map.trigger('style.load'))
    expect(drawn(map)).toEqual([peakA.name, peakB.name, highPeak.name, roadPass.name])

    rerender(<SummitMapFullscreen showPasses={false} onClose={vi.fn()} />)
    expect(drawn(map)).toEqual([peakA.name, peakB.name, highPeak.name])

    fireEvent.click(screen.getByRole('button', { name: '3,000-3,999 m' }))
    expect(drawn(map)).toEqual([highPeak.name])
  })

  it('clears the image resolver and detaches its handlers on unmount', () => {
    const { unmount } = render(<SummitMapFullscreen onClose={vi.fn()} />)
    const map = currentMap()
    unmount()
    expect(map.setMissingStyleImageResolver).toHaveBeenLastCalledWith(null)
    expect(map.handlers.filter(h => h.layer !== undefined || h.event === 'style.load')).toEqual([])
  })
})
