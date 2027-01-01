import { describe, expect, it, vi } from 'vitest'
import type { SummitVisit } from '@/api/summits'
import { PASS_IMAGE_SELECTED, SUMMIT_IMAGE_SELECTED } from '@/lib/summitMarkers'
import {
  attachSummitClusterLayers,
  SUMMIT_CLUSTER_COUNT_LAYER,
  SUMMIT_CLUSTER_LAYER,
  SUMMIT_CLUSTER_MAX_ZOOM,
  SUMMIT_CLUSTER_RADIUS,
  SUMMIT_COLLECTION_SOURCE,
  SUMMIT_POINT_LAYER,
  SUMMIT_SELECTED_LAYER,
  SUMMIT_SELECTED_SOURCE,
  splitSummitFeatures,
  summitKey,
  type SummitFeatureCollection,
} from './summitClusterLayers'

type Handler = (event: unknown) => void

class FakeSource {
  setData = vi.fn()
  getClusterExpansionZoom = vi.fn(async (_id: number) => 13)
  constructor(public options: Record<string, unknown>) {}
}

class FakeMap {
  sources = new Map<string, FakeSource>()
  layers: Array<{ id: string; filter?: unknown; layout?: Record<string, unknown> }> = []
  handlers: Array<{ event: string; layer?: string; cb: Handler }> = []
  canvas = { style: { cursor: '' } }
  styleLoaded = true
  isStyleLoaded = vi.fn(() => this.styleLoaded)
  setMissingStyleImageResolver = vi.fn()
  hasImage = vi.fn(() => false)
  addImage = vi.fn()
  easeTo = vi.fn()
  queryRenderedFeatures = vi.fn((_point: unknown, _options: { layers: string[] }): unknown[] => [])
  getCanvas = vi.fn(() => this.canvas)
  addSource = vi.fn((id: string, options: Record<string, unknown>) => {
    this.sources.set(id, new FakeSource(options))
  })
  getSource = vi.fn((id: string) => this.sources.get(id))
  addLayer = vi.fn((layer: { id: string }) => {
    this.layers.push(layer)
  })
  getLayer = vi.fn((id: string) => this.layers.find(l => l.id === id))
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
  trigger(event: string, layer?: string, payload: unknown = {}) {
    for (const h of [...this.handlers]) if (h.event === event && h.layer === layer) h.cb(payload)
  }
  /** What a full setStyle does to added sources and layers. */
  clearStyle() {
    this.sources.clear()
    this.layers = []
  }
}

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
const noCoords = entry('Synthetic Peak Without Position', 2, { lat: null, lng: null })
const saddle = entry('Synthetic Saddle', 3, { category: 'pass', subtype: 'saddle' })
const peakB = entry('Synthetic Peak B', 4)

function setup() {
  const map = new FakeMap()
  const onSelect = vi.fn()
  const layers = attachSummitClusterLayers(map as never, onSelect)
  return { map, onSelect, layers }
}

function names(map: FakeMap, id = SUMMIT_COLLECTION_SOURCE): string[] {
  const byKey = new Map([peakA, noCoords, saddle, peakB].map(s => [summitKey(s), s.name]))
  return lastData(map, id).features.map(f => byKey.get(f.properties.key) ?? '?')
}

function lastData(map: FakeMap, id = SUMMIT_COLLECTION_SOURCE): SummitFeatureCollection {
  const source = map.sources.get(id)!
  const calls = source.setData.mock.calls
  return (calls.length > 0 ? calls[calls.length - 1][0] : source.options.data) as SummitFeatureCollection
}

describe('summit features', () => {
  it('keys entries by category and OSM identity, else by name and position', () => {
    expect(summitKey(peakA)).toBe('summit:osm:N:1')
    expect(summitKey(entry('Synthetic Way Peak', 1, { osm_type: 'W' }))).toBe('summit:osm:W:1')
    expect(summitKey(entry('Synthetic Old Peak', 0, { osm_id: null, osm_type: null, lat: 47.5, lng: 11.5 }))).toBe(
      'summit:name:Synthetic Old Peak@47.5,11.5',
    )
    expect(summitKey({ ...peakA, category: 'pass' })).toBe('pass:osm:N:1')
  })

  it('splits the selected entry from the clustered rest and drops entries without position', () => {
    const { clustered, selected } = splitSummitFeatures([peakA, noCoords, saddle], saddle)
    expect(clustered.features.map(f => f.properties)).toEqual([{ key: summitKey(peakA), kind: 'summit' }])
    expect(selected.features.map(f => f.properties)).toEqual([{ key: summitKey(saddle), kind: 'pass' }])
    expect(selected.features[0].geometry.coordinates).toEqual([saddle.lng, saddle.lat])
  })
})

describe('attachSummitClusterLayers', () => {
  it('adds a clustering source and the cluster, count and point layers', () => {
    const { map, layers } = setup()
    layers.setSummits([peakA, saddle], null)

    const source = map.sources.get(SUMMIT_COLLECTION_SOURCE)!
    expect(source.options).toMatchObject({
      type: 'geojson',
      cluster: true,
      clusterRadius: SUMMIT_CLUSTER_RADIUS,
      clusterMaxZoom: SUMMIT_CLUSTER_MAX_ZOOM,
    })
    expect(SUMMIT_CLUSTER_MAX_ZOOM).toBe(10)
    expect(map.sources.get(SUMMIT_SELECTED_SOURCE)!.options).toEqual({ type: 'geojson', data: expect.anything() })
    expect(map.layers.map(l => l.id)).toEqual([
      SUMMIT_CLUSTER_LAYER,
      SUMMIT_CLUSTER_COUNT_LAYER,
      SUMMIT_POINT_LAYER,
      SUMMIT_SELECTED_LAYER,
    ])
    expect(map.layers[0].filter).toEqual(['has', 'point_count'])
    expect(map.layers[1].filter).toEqual(['has', 'point_count'])
    expect(map.layers[1].layout?.['text-field']).toEqual(['to-string', ['get', 'point_count']])
    expect(map.layers[1].layout?.['text-font']).toEqual(['Noto Sans Regular'])
    expect(map.layers[2].filter).toEqual(['!', ['has', 'point_count']])
    expect(map.layers[2].layout?.['icon-allow-overlap']).toBe(true)
    expect(map.layers[3].layout?.['icon-size']).toBeCloseTo(28 / 24)
    expect(JSON.stringify(map.layers[3].layout?.['icon-image'])).toContain(SUMMIT_IMAGE_SELECTED)
    expect(JSON.stringify(map.layers[3].layout?.['icon-image'])).toContain(PASS_IMAGE_SELECTED)
  })

  it('leaves out entries without coordinates', () => {
    const { map, layers } = setup()
    layers.setSummits([peakA, noCoords, saddle], null)
    expect(lastData(map).features).toHaveLength(2)
  })

  it('moves the selected entry out of the clusters into its own source, updating in place', () => {
    const { map, layers } = setup()
    layers.setSummits([peakA, peakB], null)
    expect(names(map)).toEqual([peakA.name, peakB.name])
    expect(names(map, SUMMIT_SELECTED_SOURCE)).toEqual([])

    layers.setSummits([peakA, peakB], peakB)
    expect(map.addSource).toHaveBeenCalledTimes(2)
    expect(names(map)).toEqual([peakA.name])
    expect(names(map, SUMMIT_SELECTED_SOURCE)).toEqual([peakB.name])
  })

  it('waits for the style and re-adds source and layers after every style load', () => {
    const { map, layers } = setup()
    map.styleLoaded = false
    layers.setSummits([peakA], null)
    expect(map.addSource).not.toHaveBeenCalled()

    map.trigger('style.load')
    expect(lastData(map).features).toHaveLength(1)

    map.clearStyle()
    layers.setSummits([peakA, peakB], peakA) // style still loading
    map.trigger('style.load')
    expect(map.addSource).toHaveBeenCalledTimes(4)
    expect(map.layers).toHaveLength(4)
    expect(names(map)).toEqual([peakB.name])
    expect(names(map, SUMMIT_SELECTED_SOURCE)).toEqual([peakA.name])
  })

  it('zooms into a clicked cluster at its expansion zoom', async () => {
    const { map, layers } = setup()
    layers.setSummits([peakA, peakB], null)
    map.trigger('click', SUMMIT_CLUSTER_LAYER, {
      features: [{ geometry: { type: 'Point', coordinates: [11.02, 47.02] }, properties: { cluster_id: 7 } }],
    })
    const source = map.sources.get(SUMMIT_COLLECTION_SOURCE)!
    expect(source.getClusterExpansionZoom).toHaveBeenCalledWith(7)
    await vi.waitFor(() => expect(map.easeTo).toHaveBeenCalledWith({ center: [11.02, 47.02], zoom: 13 }))
  })

  it('does not zoom into a cluster below a clicked summit', () => {
    const { map, layers } = setup()
    layers.setSummits([peakA, peakB, saddle], peakA)
    map.queryRenderedFeatures.mockReturnValueOnce([{ properties: { key: summitKey(peakA) } }])
    const point = { x: 5, y: 6 }
    map.trigger('click', SUMMIT_CLUSTER_LAYER, {
      point,
      features: [{ geometry: { type: 'Point', coordinates: [11.02, 47.02] }, properties: { cluster_id: 7 } }],
    })
    expect(map.queryRenderedFeatures).toHaveBeenCalledWith(point, {
      layers: [SUMMIT_POINT_LAYER, SUMMIT_SELECTED_LAYER],
    })
    expect(map.sources.get(SUMMIT_COLLECTION_SOURCE)!.getClusterExpansionZoom).not.toHaveBeenCalled()
  })

  it('selects the summit behind a clicked marker by key, also after the list changed', () => {
    const { map, layers, onSelect } = setup()
    layers.setSummits([peakA, noCoords, saddle], null)
    map.trigger('click', SUMMIT_POINT_LAYER, { features: [{ properties: { key: summitKey(saddle) } }] })
    expect(onSelect).toHaveBeenLastCalledWith(saddle)

    // A rendered feature from before a list change still resolves to its own entry.
    layers.setSummits([saddle, peakB, peakA], null)
    map.trigger('click', SUMMIT_POINT_LAYER, { features: [{ properties: { key: summitKey(peakA) } }] })
    expect(onSelect).toHaveBeenLastCalledWith(peakA)

    // An entry no longer in the list is ignored.
    layers.setSummits([peakB], null)
    map.trigger('click', SUMMIT_POINT_LAYER, { features: [{ properties: { key: summitKey(peakA) } }] })
    expect(onSelect).toHaveBeenCalledTimes(2)
  })

  it('keeps the selected marker clickable', () => {
    const { map, layers, onSelect } = setup()
    layers.setSummits([peakA, peakB], peakA)
    map.trigger('click', SUMMIT_SELECTED_LAYER, { features: [{ properties: { key: summitKey(peakA) } }] })
    expect(onSelect).toHaveBeenCalledWith(peakA)
  })

  it('shows a pointer over clusters and markers', () => {
    const { map } = setup()
    map.trigger('mouseenter', SUMMIT_CLUSTER_LAYER)
    expect(map.canvas.style.cursor).toBe('pointer')
    map.trigger('mouseleave', SUMMIT_CLUSTER_LAYER)
    expect(map.canvas.style.cursor).toBe('')
    map.trigger('mouseenter', SUMMIT_POINT_LAYER)
    expect(map.canvas.style.cursor).toBe('pointer')
    map.trigger('mouseleave', SUMMIT_POINT_LAYER)
    map.trigger('mouseenter', SUMMIT_SELECTED_LAYER)
    expect(map.canvas.style.cursor).toBe('pointer')
  })

  it('registers the image resolver once and removes it and all handlers on destroy', () => {
    const { map, layers } = setup()
    map.trigger('style.load')
    map.trigger('style.load')
    expect(map.setMissingStyleImageResolver).toHaveBeenCalledTimes(1)
    expect(map.handlers.length).toBeGreaterThan(0)

    layers.destroy()
    expect(map.setMissingStyleImageResolver).toHaveBeenLastCalledWith(null)
    expect(map.handlers).toHaveLength(0)
  })
})
