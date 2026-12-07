import { describe, expect, it, vi } from 'vitest'
import { SUMMIT_UNVISITED_MIN_ZOOM, summitLabelColors, summitTextField } from './summitLabels'
import {
  SUMMIT_VISITED_MIN_ZOOM,
  SUMMITS_LAYER,
  SUMMITS_SOURCE,
  SUMMITS_VISITED_LAYER,
  summitOverlayActive,
  syncSummitOverlay,
  type SyncSummitOverlayOptions,
} from './summitOverlay'

type Call = [string, ...unknown[]]

function fakeMap() {
  const calls: Call[] = []
  const layers: Array<{ id: string; minzoom?: number }> = []
  const sources = new Map<string, Record<string, unknown>>()
  const map = {
    calls,
    layers,
    sources,
    getLayer: vi.fn((id: string) => layers.find(l => l.id === id)),
    addLayer: vi.fn((layer: { id: string; minzoom?: number }, beforeId?: string) => {
      calls.push(['addLayer', layer.id, beforeId])
      const idx = beforeId ? layers.findIndex(l => l.id === beforeId) : -1
      if (idx >= 0) layers.splice(idx, 0, layer)
      else layers.push(layer)
    }),
    removeLayer: vi.fn((id: string) => {
      calls.push(['removeLayer', id])
      const idx = layers.findIndex(l => l.id === id)
      if (idx >= 0) layers.splice(idx, 1)
    }),
    getSource: vi.fn((id: string) => sources.get(id)),
    addSource: vi.fn((id: string, spec: Record<string, unknown>) => {
      calls.push(['addSource', id])
      sources.set(id, spec)
    }),
    removeSource: vi.fn((id: string) => {
      calls.push(['removeSource', id])
      sources.delete(id)
    }),
  }
  return map as typeof map & Parameters<typeof syncSummitOverlay>[0]
}

function options(overrides: Partial<SyncSummitOverlayOptions> = {}): SyncSummitOverlayOptions {
  return {
    showSummits: true,
    adminEnabled: true,
    userId: 'u1',
    tileVersionPending: false,
    onlyVisited: false,
    tileVersion: 'v3:1',
    tileBaseUrl: 'http://tiles.test',
    lastSourceKey: { current: '' },
    textField: summitTextField('all', { units: 'metric', locale: 'en-US' }),
    labelColors: summitLabelColors(null),
    applyLabelStyle: vi.fn(),
    onLayersReady: vi.fn(),
    ...overrides,
  }
}

const ids = (map: ReturnType<typeof fakeMap>) => map.layers.map(l => l.id)

describe('syncSummitOverlay', () => {
  it('adds the source and both layers, visited on top, then puts route layers back on top', () => {
    const map = fakeMap()
    const onLayersReady = vi.fn(() => {
      map.calls.push(['onLayersReady'])
    })
    syncSummitOverlay(map, options({ onLayersReady }))
    expect(ids(map)).toEqual([SUMMITS_LAYER, SUMMITS_VISITED_LAYER])
    expect(map.layers.find(l => l.id === SUMMITS_LAYER)?.minzoom).toBe(SUMMIT_UNVISITED_MIN_ZOOM)
    expect(map.layers.find(l => l.id === SUMMITS_VISITED_LAYER)?.minzoom).toBe(SUMMIT_VISITED_MIN_ZOOM)
    const source = map.sources.get(SUMMITS_SOURCE)
    expect(source).toMatchObject({
      minzoom: 7,
      maxzoom: 14,
      tiles: ['http://tiles.test/summits/{z}/{x}/{y}?user_id=u1&v=v3%3A1'],
    })
    // Both layers are added before the route layers are moved back on top.
    expect(map.calls.map(c => c[0])).toEqual(['addSource', 'addLayer', 'addLayer', 'onLayersReady'])
    expect(onLayersReady).toHaveBeenCalledTimes(1)
  })

  it('"only visited" removes only the unvisited layer; re-adding puts it below the visited layer', () => {
    const map = fakeMap()
    const lastSourceKey = { current: '' }
    syncSummitOverlay(map, options({ lastSourceKey }))
    map.calls.length = 0

    syncSummitOverlay(map, options({ lastSourceKey, onlyVisited: true }))
    expect(ids(map)).toEqual([SUMMITS_VISITED_LAYER])
    expect(map.calls).toEqual([['removeLayer', SUMMITS_LAYER]])
    expect(map.sources.has(SUMMITS_SOURCE)).toBe(true)

    map.calls.length = 0
    syncSummitOverlay(map, options({ lastSourceKey, onlyVisited: false }))
    expect(map.calls).toEqual([['addLayer', SUMMITS_LAYER, SUMMITS_VISITED_LAYER]])
    expect(ids(map)).toEqual([SUMMITS_LAYER, SUMMITS_VISITED_LAYER])
  })

  it('removes both layers before the source when the overlay is switched off', () => {
    const map = fakeMap()
    syncSummitOverlay(map, options())
    map.calls.length = 0
    syncSummitOverlay(map, options({ showSummits: false }))
    expect(map.calls).toEqual([
      ['removeLayer', SUMMITS_VISITED_LAYER],
      ['removeLayer', SUMMITS_LAYER],
      ['removeSource', SUMMITS_SOURCE],
    ])
    expect(map.layers).toEqual([])
  })

  it('removes everything when the admin disables the summits layer', () => {
    const map = fakeMap()
    syncSummitOverlay(map, options())
    syncSummitOverlay(map, options({ adminEnabled: false }))
    expect(map.layers).toEqual([])
    expect(map.sources.has(SUMMITS_SOURCE)).toBe(false)
  })

  it('removes both layers before the source when the tile version changes, then re-adds them', () => {
    const map = fakeMap()
    const lastSourceKey = { current: '' }
    syncSummitOverlay(map, options({ lastSourceKey }))
    map.calls.length = 0
    syncSummitOverlay(map, options({ lastSourceKey, tileVersion: 'v3:2' }))
    expect(map.calls).toEqual([
      ['removeLayer', SUMMITS_VISITED_LAYER],
      ['removeLayer', SUMMITS_LAYER],
      ['removeSource', SUMMITS_SOURCE],
      ['addSource', SUMMITS_SOURCE],
      ['addLayer', SUMMITS_LAYER, undefined],
      ['addLayer', SUMMITS_VISITED_LAYER, undefined],
    ])
    expect(lastSourceKey.current).toBe('u1|v3:2')
  })

  it('waits for the user and the tile version lookup', () => {
    for (const o of [options({ userId: '' }), options({ tileVersionPending: true })]) {
      const map = fakeMap()
      syncSummitOverlay(map, o)
      expect(map.calls).toEqual([])
      expect(o.onLayersReady).not.toHaveBeenCalled()
    }
  })
})

describe('summitOverlayActive', () => {
  const gate = { showSummits: true, adminEnabled: true, userId: 'u1', tileVersionPending: false }
  it('is true only when the layers are actually drawn', () => {
    expect(summitOverlayActive(gate)).toBe(true)
    expect(summitOverlayActive({ ...gate, showSummits: false })).toBe(false)
    expect(summitOverlayActive({ ...gate, adminEnabled: false })).toBe(false)
    expect(summitOverlayActive({ ...gate, userId: '' })).toBe(false)
    expect(summitOverlayActive({ ...gate, tileVersionPending: true })).toBe(false)
  })
})
