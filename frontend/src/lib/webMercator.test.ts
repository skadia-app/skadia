import { describe, expect, it } from 'vitest'
import { tileAt } from './webMercator'

describe('tileAt', () => {
  it.each<[[number, number], number, { x: number; y: number }]>([
    [[0, 0], 0, { x: 0, y: 0 }],
    [[10, 50], 1, { x: 1, y: 0 }],
    [[10, 50], 8, { x: 135, y: 86 }],
    [[-60, -30], 3, { x: 2, y: 4 }],
    // Longitude wraps at the date line; latitude still uses the nearest row.
    [[180, 90], 2, { x: 0, y: 0 }],
    [[-180, 90], 2, { x: 0, y: 0 }],
    [[-200, -89.9], 2, { x: 3, y: 3 }],
  ])('finds the tile of %j at zoom %i', (position, z, tile) => {
    expect(tileAt(position, z)).toEqual({ z, ...tile })
  })
  it.each([-720, -360, 360, 720])('wraps the same position in the world copy offset by %i degrees', offset => {
    expect(tileAt([10 + offset, 50], 8)).toEqual(tileAt([10, 50], 8))
    expect(tileAt([-60 + offset, -30], 3)).toEqual(tileAt([-60, -30], 3))
  })
})
