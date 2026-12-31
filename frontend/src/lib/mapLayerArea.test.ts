import { describe, expect, it } from 'vitest'
import { isInArea, type MapArea, parseArea, tileInMiddle, tilesInArea } from './mapLayerArea'
import { tileAt } from './webMercator'

describe('parseArea', () => {
  it.each<[string[], ReturnType<typeof parseArea>]>([
    [['', '', '', ''], { area: null, problem: null }],
    [['10.5', '-47', '12', '0'], { area: [10.5, -47, 12, 0], problem: null }],
    [['-180', '-85.0511', '180', '85.0511'], { area: [-180, -85.0511, 180, 85.0511], problem: null }],
    [['10', '', '12', ' '], { area: null, problem: 'incomplete' }],
    [['12', '47', '10', '48'], { area: null, problem: 'invalid' }],
    [['10', '48', '12', '48'], { area: null, problem: 'invalid' }],
    [['170', '47', '181', '48'], { area: null, problem: 'invalid' }],
    [['10', '47', '12', '85.06'], { area: null, problem: 'invalid' }],
    [['10', '47', 'NaN', '48'], { area: null, problem: 'invalid' }],
  ])('reads %j', (sides, expected) => {
    expect(parseArea(sides)).toEqual(expected)
  })
})

describe('tilesInArea', () => {
  it('names all tiles without an area or for the whole map', () => {
    const all = { left: 0, right: 7, top: 0, bottom: 7 }
    expect(tilesInArea(null, 3)).toEqual(all)
    expect(tilesInArea([-180, -85.0511, 180, 85.0511], 3)).toEqual(all)
  })

  it('leaves out a tile the area only touches with its edge', () => {
    expect(tilesInArea([0, 0, 90, 66.6], 2)).toEqual({ left: 2, right: 2, top: 0, bottom: 1 })
    expect(tilesInArea([-90, -10, 0, 0], 2)).toEqual({ left: 1, right: 1, top: 2, bottom: 2 })
  })

  it('contains the tile of every point of the area', () => {
    const area: MapArea = [10, 47, 12, 48]
    const { left, right, top, bottom } = tilesInArea(area, 9)
    expect(tileAt([10, 48], 9)).toMatchObject({ x: left, y: top })
    expect(tileAt([12, 47], 9)).toMatchObject({ x: right, y: bottom })
  })
})

describe('tileInMiddle', () => {
  const template = 'https://tiles.example.org/{z}/{x}/{y}.png'
  it.each<[MapArea, number | null, number | null, { z: number; x: number; y: number }]>([
    [[-180, -85.0511, 180, 85.0511], null, null, { z: 0, x: 0, y: 0 }],
    // Exactly as wide as a tile of zoom 4.
    [[0, 40, 22.5, 50], null, null, { z: 4, x: 8, y: 5 }],
    [[10, 47, 12, 48], null, null, { z: 8, x: 135, y: 89 }],
    [[10, 47, 12, 48], 0, 5, { z: 5, x: 16, y: 11 }],
    [[10, 47, 12, 48], 10, null, { z: 10, x: 543, y: 358 }],
    [[10, 47, 10.00001, 47.00001], null, null, { z: 22, x: 2213660, y: 1475246 }],
    [[179.99999999999997, 0, 180, 1], null, 24, { z: 24, x: 2 ** 24 - 1, y: 8365305 }],
  ])('picks a tile of %j with the limits %s and %s', (area, min, max, tile) => {
    expect(tileInMiddle(area, template, min, max)).toEqual(tile)
    const { left, right, top, bottom } = tilesInArea(area, tile.z)
    expect(tile.x).toBeGreaterThanOrEqual(left)
    expect(tile.x).toBeLessThanOrEqual(right)
    expect(tile.y).toBeGreaterThanOrEqual(top)
    expect(tile.y).toBeLessThanOrEqual(bottom)
  })
})

it('does not choose an area tile outside an empty quadkey range', () => {
  expect(tileInMiddle([10, 47, 12, 48], 'https://tiles.example.org/{quadkey}.png', 0, 0)).toBeNull()
  expect(tileInMiddle([10, 47, 12, 48], 'https://tiles.example.org/{quadkey}.png', 0, 1)?.z).toBe(1)
})

it.each<[MapArea, number, number, boolean]>([
  [[1, 45, 19, 56], 11, 48, true],
  [[1, 45, 19, 56], 1, 45, true],
  [[1, 45, 19, 56], 0.9, 48, false],
  [[1, 45, 19, 56], 19.1, 48, false],
  [[1, 45, 19, 56], 11, 44.9, false],
  [[1, 45, 19, 56], 11, 56.1, false],
  // The next worlds to the east and to the west.
  [[1, 45, 19, 56], 371, 48, true],
  [[1, 45, 19, 56], -349, 48, true],
  [[1, 45, 19, 56], 380, 48, false],
  [[-180, -85, 180, 85], 179.9, 0, true],
])('tells whether an area %j has the place %s, %s', (area, lng, lat, expected) => {
  expect(isInArea(area, lng, lat)).toBe(expected)
})
