import { expect, it, vi } from 'vitest'
import type { Map as MapLibreMap } from '@/lib/maplibre'
import { attachRulerLayers } from '../../ruler/rulerMapLayers'
import { highlightTrack, panelPadding, zoomToResult } from './resultTrack'

it('reserves the occupied side or bottom, including a wide preview, and delegates camera changes', () => {
  function element(left: number, top: number, width: number, height: number) {
    const div = document.createElement('div')
    div.getBoundingClientRect = () => new DOMRect(left, top, width, height)
    return div
  }
  const canvas = element(20, 40, 1200, 800)
  const map = {
    getCanvas: () => canvas,
    getCenter: () => ({ lng: -179 }),
    fitBounds: vi.fn(),
  } as unknown as MapLibreMap
  const side = element(860, 104, 340, 700)
  const card = element(550, 154, 310, 350)
  const padding = panelPadding(map, side, card, false)
  expect(padding.right).toBeGreaterThan(670)
  const sheet = element(20, 500, 1200, 340)
  const sheetOnly = panelPadding(map, sheet, null, true)
  expect(sheetOnly.bottom).toBe(364)
  expect(panelPadding(map, sheet, element(20, 550, 1200, 290), true)).toEqual(sheetOnly)
  const tight = panelPadding(map, sheet, element(20, 45, 1200, 455), true)
  expect(tight.bottom).toBe(752)
  const root = document.createElement('div')
  root.className = 'maplibregl-map'
  const controls = element(30, 50, 42, 100)
  controls.className = 'maplibregl-ctrl-top-left'
  const pickers = document.createElement('div')
  pickers.dataset.tourSearch = 'true'
  pickers.append(element(40, 780, 160, 32))
  root.append(canvas, controls, side, pickers)
  const section = panelPadding(map, side, null, false, true)
  expect(section.left).toBe(100)
  expect(section.right).toBe(408)
  expect(section.bottom).toBe(96)
  const zoom = vi.fn()
  zoomToResult(map, [179, 2, 181, 4], padding, zoom)
  expect(zoom).toHaveBeenCalledWith([-181, 2, -179, 4], padding)
  expect(map.fitBounds).not.toHaveBeenCalled()
  zoomToResult(map, [179, 2, 181, 4], padding)
  expect(map.fitBounds).toHaveBeenCalledWith(
    [-181, 2, -179, 4],
    expect.objectContaining({ padding, pitch: 0, roll: 0 }),
  )
})

it.each([false, true])('settles above late layers with a resting ruler mounted first: %s', rulerFirst => {
  const layers = new Set(['base'])
  const sources = new Set(['base'])
  const on = vi.fn()
  const off = vi.fn()
  const map = {
    addLayer: ({ id }: { id: string }) => layers.add(id),
    getLayer: (id: string) => layers.has(id),
    moveLayer: (id: string) => {
      layers.delete(id)
      layers.add(id)
    },
    removeLayer: (id: string) => layers.delete(id),
    getLayersOrder: () => Array.from(layers),
    addSource: (id: string) => sources.add(id),
    getSource: (id: string) => sources.has(id),
    removeSource: (id: string) => sources.delete(id),
    on,
    off,
  } as unknown as MapLibreMap
  const ruler = () => attachRulerLayers(map, '#123456')
  const first = rulerFirst && ruler()
  const remove = highlightTrack(
    map,
    {
      type: 'MultiLineString',
      coordinates: [
        [
          [1, 2],
          [1, 3],
        ],
      ],
    },
    '#121212',
  )
  const track = Array.from(layers).slice(-2)
  const removeRuler = first || ruler()
  const measurement = Array.from(layers).filter(id => id.startsWith('ruler-'))
  const moves = vi.spyOn(map, 'moveLayer')
  layers.add('fog')
  function styleData() {
    for (const [event, raise] of on.mock.calls) if (event === 'styledata') raise()
  }
  styleData()
  expect(Array.from(layers)).toEqual(['base', 'fog', ...measurement, ...track])
  moves.mockClear()
  styleData()
  styleData()
  expect(moves).not.toHaveBeenCalled()
  remove()
  expect(Array.from(layers)).toEqual(['base', 'fog', ...measurement])
  removeRuler()
  for (const [event, raise] of on.mock.calls) expect(off).toHaveBeenCalledWith(event, raise)
  expect(Array.from(layers)).toEqual(['base', 'fog'])
  expect(Array.from(sources)).toEqual(['base'])
})
