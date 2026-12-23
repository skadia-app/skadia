import { describe, expect, it } from 'vitest'
import type { Map as MapLibreMap } from 'maplibre-gl'
import { isTooFarOut } from './mapOverlay'

interface FakeLayer {
  minzoom?: number
  maxzoom?: number
  hidden?: boolean
  source?: object
}

const VECTOR = { tileSize: 512, minzoom: 0 }

/** Whether the overlay `a` shows nothing yet, for a map with these layers. */
function tooFarOut(zoom: number, layers: Record<string, FakeLayer>): boolean {
  const map = {
    getZoom: () => zoom,
    getLayersOrder: () => Object.keys(layers),
    getLayer: (id: string) => ({ ...layers[id], source: id }),
    getLayoutProperty: (id: string) => (layers[id].hidden ? 'none' : undefined),
    getSource: (id: string) => layers[id].source ?? VECTOR,
  }
  return isTooFarOut(map as unknown as MapLibreMap, ['a'])
}

describe('isTooFarOut', () => {
  it.each([
    ['small images', { tileSize: 256, roundZoom: true, minzoom: 8 }, 6.5],
    ['large images', { tileSize: 512, roundZoom: true, minzoom: 8 }, 7.5],
    ['vector tiles', { tileSize: 512, roundZoom: false, minzoom: 8 }, 8],
  ])('follows the zoom at which the map asks for %s', (_, source, first) => {
    expect(tooFarOut(first - 0.01, { a: { source } })).toBe(true)
    expect(tooFarOut(first, { a: { source } })).toBe(false)
  })

  it('follows the zoom of the layer', () => {
    expect(tooFarOut(8.9, { a: { minzoom: 9 } })).toBe(true)
    expect(tooFarOut(9, { a: { minzoom: 9 } })).toBe(false)
  })

  it('needs all layers of an overlay to be out of sight', () => {
    const near = { minzoom: 12 }
    expect(tooFarOut(10, { 'a:1': near, 'a:2': near })).toBe(true)
    expect(tooFarOut(10, { 'a:1': near, 'a:2': {} })).toBe(false)
    expect(tooFarOut(10, { 'a:1': near, 'a:2': { hidden: true } })).toBe(true)
    // Between the zoom levels of both, a map further out shows something too.
    expect(tooFarOut(10, { 'a:1': near, 'a:2': { maxzoom: 8 } })).toBe(false)
  })

  it('says nothing about overlays that are off, missing or only for a map further out', () => {
    expect(tooFarOut(5, { a: { minzoom: 9, hidden: true } })).toBe(false)
    expect(tooFarOut(5, { b: { minzoom: 9 } })).toBe(false)
    expect(tooFarOut(10, { a: { maxzoom: 8 } })).toBe(false)
  })
})
