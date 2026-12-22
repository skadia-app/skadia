import { describe, expect, it, vi } from 'vitest'
import { testTileFor } from './tileTest'

vi.mock('@/lib/mapViewport', () => ({
  loadViewport: () => ({ center: [10, 47], zoom: 5 }),
  INITIAL_MAP_CENTER: [10, 47],
  INITIAL_MAP_ZOOM: 5,
}))

describe('manual tile test zoom range', () => {
  const template = 'https://tiles.example.org/{quadkey}.png'
  const tiles = { minZoom: 0, maxZoom: 0, tileSize: 256, area: null }
  it('does not select a tile above the explicit maximum', () => {
    expect(testTileFor(template, tiles)).toBeNull()
    expect(testTileFor(template, { ...tiles, area: [10, 47, 12, 48] })).toBeNull()
    expect(testTileFor(template, { ...tiles, maxZoom: 1 })?.z).toBe(1)
  })
})
