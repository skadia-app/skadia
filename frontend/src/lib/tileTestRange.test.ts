import { describe, expect, it, vi } from 'vitest'
import { testTileFor } from './tileTest'

vi.mock('@/lib/mapViewport', () => ({
  loadViewport: () => ({ center: [10, 47], zoom: 5 }),
  INITIAL_MAP_CENTER: [10, 47],
  INITIAL_MAP_ZOOM: 5,
}))

describe('manual tile test zoom range', () => {
  const template = 'https://tiles.example.org/{quadkey}.png'
  it('does not select a tile above the explicit maximum', () => {
    expect(testTileFor(template, 0, 0)).toBeNull()
    expect(testTileFor(template, 0, 1)?.z).toBe(1)
  })
})
