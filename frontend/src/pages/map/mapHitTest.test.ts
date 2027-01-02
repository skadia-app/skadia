import { describe, expect, it } from 'vitest'
import type { Map as MapLibreMap, MapMouseEvent } from '@/lib/maplibre'
import { AVALANCHE_AREAS } from '@/lib/avalancheReports'
import { CLOSURE_LINE_LAYERS, CLOSURE_SYMBOL_LAYERS } from '@/lib/trailClosures'
import {
  avalancheRegionAt,
  closuresAt,
  hitClosureSymbol,
  hitMapObject,
  hitOtherThanRegion,
  leaveClosureOrSegment,
} from './mapHitTest'

const [, LINE] = CLOSURE_LINE_LAYERS
const [ALONG, SYMBOL] = CLOSURE_SYMBOL_LAYERS
const point = { x: 10, y: 10 }

/** A notice, with a symbol at a place or a line. */
const symbolAt = (id: number, place: number | null) => ({
  properties: { id },
  geometry: place === null ? { type: 'LineString' } : { type: 'Point', coordinates: [place, 47] },
})

/** A map with these layers at the point, each with the ids of its features. */
const mapWith = (features: Record<string, number[]>, inSource: ReturnType<typeof symbolAt>[] = []) =>
  ({
    getLayer: (id: string) => (id in features ? {} : undefined),
    queryRenderedFeatures: (_: unknown, { layers }: { layers: string[] }) =>
      layers.flatMap(layer => features[layer].map(id => symbolAt(id, layer === SYMBOL ? id : null))),
    querySourceFeatures: (_: string, { filter }: { filter: string }) => (filter === 'shown' ? inSource : []),
    getFilter: () => 'shown',
  }) as unknown as MapLibreMap

it.each([
  ['a line', { [LINE]: [1] }, [1]],
  ['a symbol above a segment', { [SYMBOL]: [1], 'segments-overlay-lines': [9] }, [1]],
  ['a segment above a line', { [LINE]: [1], 'segments-overlay-lines': [9] }, []],
  [
    'a line below a suggestion and an own marker',
    { [LINE]: [1], 'suggestion-layer-0': [9], 'custom-markers-circles': [9] },
    [1],
  ],
  ['the inside of an area', { 'trail-closures:areas': [1] }, []],
  ['several notices, one of them twice', { [SYMBOL]: [1], [ALONG]: [1], [LINE]: [1, 2] }, [1, 2]],
  ['nothing', {}, []],
])('%s', (_, features, ids) => {
  expect(closuresAt(mapWith(features), point)).toEqual(ids)
})

it('keeps the menu of a place and activities reachable', () => {
  expect(hitMapObject(mapWith({ [LINE]: [1], [SYMBOL]: [1] }), [10, 10])).toBe(false)
})

it('only a symbol takes a click from a segment', () => {
  expect(hitClosureSymbol(mapWith({ [LINE]: [1] }), point)).toBe(false)
  expect(hitClosureSymbol(mapWith({ [ALONG]: [1] }), point)).toBe(true)
})

it('opens every notice of the same place, though the map draws one symbol', () => {
  const inSource = [symbolAt(1, 1), symbolAt(2, 1), symbolAt(3, 3)]
  expect(closuresAt(mapWith({ [SYMBOL]: [1] }, inSource), point)).toEqual([1, 2])
  expect(closuresAt(mapWith({ [LINE]: [1] }, inSource), point)).toEqual([1])
})

describe('the pointer of the mouse', () => {
  /** What the pointer is after the mouse has left a feature at the point, `apart` pixels from another one. */
  const pointerAfter = (layer: string, apart: number, type = 'mousemove') => {
    const canvas = { style: { cursor: 'pointer' } }
    const map = {
      getCanvas: () => canvas,
      getLayer: (id: string) => (id === layer ? {} : undefined),
      queryRenderedFeatures: (area: { x: number; y: number } | [number, number][]) => {
        const reach = Array.isArray(area) ? area[1][0] - point.x : 0
        return reach >= apart ? [symbolAt(1, null)] : []
      },
    } as unknown as MapLibreMap
    leaveClosureOrSegment(map, { point, originalEvent: { type } } as unknown as MapMouseEvent)
    return canvas.style.cursor
  }

  it.each([ALONG, SYMBOL, LINE, 'segments-overlay-lines'])('stays a hand over %s', layer => {
    expect(pointerAfter(layer, 0)).toBe('pointer')
  })

  it('is no hand beside a line, though a click there still opens it', () => {
    expect(pointerAfter(LINE, 3)).toBe('')
  })

  it('is no hand inside an area or once the mouse is off the map', () => {
    expect(pointerAfter('trail-closures:areas', 0)).toBe('')
    expect(pointerAfter(LINE, 0, 'mouseout')).toBe('')
  })
})

it.each([
  ['a closed trail', { [LINE]: [1] }, true],
  ['a segment', { 'segments-overlay-lines': [1] }, true],
  ['an own marker', { 'custom-markers-circles': [1] }, true],
  ['the inside of a closed area', { 'trail-closures:areas': [1] }, false],
  ['nothing', {}, false],
])('leaves a click to %s before a region with an avalanche report', (_, features, other) => {
  expect(hitOtherThanRegion(mapWith({ ...features, [AVALANCHE_AREAS]: [1] }), point, true)).toBe(other)
})

it('leaves a click to an activity only while activities open', () => {
  const map = {
    getLayer: (id: string) => id === 'heatmap-lines' || undefined,
    queryRenderedFeatures: () => [{ properties: { activity_id: 'a' } }],
  } as unknown as MapLibreMap
  expect(hitOtherThanRegion(map, point, true)).toBe(true)
  expect(hitOtherThanRegion(map, point, false)).toBe(false)
})

it('finds the first of two regions at a border, and none beside them', () => {
  const map = (regions: string[]) =>
    ({
      getLayer: () => ({}),
      queryRenderedFeatures: () => regions.map(region => ({ properties: { region } })),
    }) as unknown as MapLibreMap
  expect(avalancheRegionAt(map(['XX-01', 'XX-02']), point)).toBe('XX-01')
  expect(avalancheRegionAt(map([]), point)).toBeNull()
})
