import { act, renderHook } from '@testing-library/react'
import type * as maplibregl from 'maplibre-gl'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { useLayerOrder } from '../useLayerOrder'

const LS_KEY = 'skadia-layer-order'

describe('useLayerOrder applyOrder', () => {
  beforeEach(() => localStorage.clear())
  afterEach(() => localStorage.clear())

  it.each([
    ['below the activities', 'heatmap-lines', ['land', 'two', 'one', 'heatmap-lines', 'waters-layer']],
    ['without activities', undefined, ['land', 'heatmap-lines', 'two', 'one', 'waters-layer']],
  ])('arranges the lower layers %s', (_, anchor, expected) => {
    const { result } = renderHook(() => useLayerOrder())
    act(() => result.current.addUserEntry('user-1', 'below', ['one']))
    act(() => result.current.addUserEntry('user-2', 'below', ['two']))
    let layers = ['land', 'one', 'waters-layer', 'two', 'heatmap-lines']
    const map = {
      getLayersOrder: () => layers,
      getLayer: (id: string) => layers.includes(id),
      moveLayer: (id: string, before?: string) => {
        layers = layers.filter(other => other !== id)
        layers.splice(before ? layers.indexOf(before) : layers.length, 0, id)
      },
    }
    result.current.applyOrder(map as unknown as maplibregl.Map, () => anchor)
    expect(layers).toEqual(expected)
  })
})

describe('useLayerOrder moveTo', () => {
  beforeEach(() => localStorage.clear())
  afterEach(() => localStorage.clear())

  it.each([
    ['the end of a zone', 'summits', null],
    ['another entry', 'waters', 'coverage-noise'],
  ])('moves to %s without changing the previous order or the default one', (_, key, target) => {
    const { result } = renderHook(() => useLayerOrder())
    const before = result.current.layerEntries
    const copy = structuredClone(before)
    act(() => result.current.moveTo(key, target, 'below'))
    expect(result.current.layerEntries.find(e => e.key === key)?.zone).toBe('below')
    expect(before).toEqual(copy)
    localStorage.clear()
    expect(renderHook(() => useLayerOrder()).result.current.layerEntries).toEqual(copy)
  })
})

describe('useLayerOrder summit ids', () => {
  beforeEach(() => {
    localStorage.clear()
  })
  afterEach(() => {
    localStorage.clear()
  })

  it('keeps the place of a saved user layer but takes over its new ids', () => {
    const saved = (id: string) => ({ key: 'user-5', zone: 'above', maplibreIds: [id] })
    localStorage.setItem(LS_KEY, JSON.stringify([saved('old-id')]))
    const { result } = renderHook(() => useLayerOrder())
    act(() => result.current.addUserEntry('user-5', 'below', ['new-id']))
    expect(result.current.layerEntries.find(e => e.key === 'user-5')).toEqual(saved('new-id'))
    expect(JSON.parse(localStorage.getItem(LS_KEY) ?? '[]')).toContainEqual(saved('new-id'))
    const before = result.current.layerEntries
    act(() => result.current.addUserEntry('user-5', 'below', ['new-id']))
    expect(result.current.layerEntries).toBe(before)
  })

  it('picks up the visited summit layer in a saved order that knows only the unvisited one', () => {
    localStorage.setItem(
      LS_KEY,
      JSON.stringify([
        { key: 'waters', zone: 'above', maplibreIds: ['waters-layer'] },
        { key: 'summits', zone: 'above', maplibreIds: ['summits-layer'] },
      ]),
    )
    const { result } = renderHook(() => useLayerOrder())
    // mergeWithDefaults keeps the saved entry and its saved position.
    const keys = result.current.layerEntries.filter(e => e.zone === 'above').map(e => e.key)
    expect(keys.slice(0, 3)).toEqual(['trailClosures', 'waters', 'summits'])
    expect(result.current.layerEntries.find(e => e.key === 'summits')?.maplibreIds).toEqual(['summits-layer'])

    act(() => {
      result.current.registerIds('summits', ['summits-layer', 'summits-visited-layer'])
    })
    expect(result.current.layerEntries.find(e => e.key === 'summits')?.maplibreIds).toEqual([
      'summits-layer',
      'summits-visited-layer',
    ])
    const persisted = JSON.parse(localStorage.getItem(LS_KEY) ?? '[]') as Array<{ key: string; maplibreIds: string[] }>
    expect(persisted.find(e => e.key === 'summits')?.maplibreIds).toEqual(['summits-layer', 'summits-visited-layer'])

    // applyOrder moves each id to the top in turn: the visited layer ends above the unvisited one.
    const present = new Set(['waters-layer', 'summits-layer', 'summits-visited-layer'])
    const moved: string[] = []
    const map = {
      getLayersOrder: () => [...present],
      moveLayer: vi.fn((id: string) => {
        moved.push(id)
      }),
    }
    result.current.applyOrder(map as unknown as maplibregl.Map)
    expect(moved.indexOf('summits-visited-layer')).toBe(moved.indexOf('summits-layer') + 1)
    // The first entry of the list (waters) ends on top of the map.
    expect(moved.at(-1)).toBe('waters-layer')
  })
})

describe('useLayerOrder with the closed trails and the avalanche reports', () => {
  beforeEach(() => localStorage.clear())
  afterEach(() => localStorage.clear())

  const keysOf = (zone: string) =>
    renderHook(() => useLayerOrder())
      .result.current.layerEntries.filter(entry => entry.zone === zone)
      .map(({ key }) => key)
  const save = (zone: string, ...keys: string[]) =>
    localStorage.setItem(LS_KEY, JSON.stringify(keys.map(key => ({ key, zone, maplibreIds: [] }))))

  it('starts with the closed trails on top and the avalanche reports first below the activities', () => {
    expect(keysOf('above')[0]).toBe('trailClosures')
    expect(keysOf('below')[0]).toBe('avalancheReports')
  })

  it('puts them on top of an order from before they existed, and other new layers at the end', () => {
    save('above', 'waters', 'summits', 'forests', 'amenities')
    const order = keysOf('above')
    expect(order.slice(0, 5)).toEqual(['trailClosures', 'waters', 'summits', 'forests', 'amenities'])
    expect(order.indexOf('visitedPois')).toBeGreaterThan(4)
  })

  it('puts the avalanche reports first below the activities in an order from before they existed', () => {
    save('below', 'summits')
    expect(keysOf('below').slice(0, 2)).toEqual(['avalancheReports', 'summits'])
  })

  it('keeps the place the user gave them', () => {
    save('above', 'waters', 'trailClosures', 'summits')
    expect(keysOf('above').slice(0, 3)).toEqual(['waters', 'trailClosures', 'summits'])
  })
})
