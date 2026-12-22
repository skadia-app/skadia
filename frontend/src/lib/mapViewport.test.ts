import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { loadViewport, saveViewport, type StoredViewport } from './mapViewport'

const viewport: StoredViewport = { center: [10, 50], zoom: 8, viewMode: 'tracks', baseStyle: 'osm' }

describe('stored viewport', () => {
  beforeEach(() => localStorage.clear())
  afterEach(() => vi.restoreAllMocks())

  it('returns what was saved', () => {
    expect(loadViewport()).toBeNull()
    saveViewport(viewport)
    expect(loadViewport()).toEqual(viewport)
  })

  it.each(['{', '5', '{}', '{"center":"here","zoom":8}', '{"center":[10],"zoom":8}', '{"center":[10,50]}'])(
    'ignores a value without a usable position (%s)',
    stored => {
      localStorage.setItem('skadia-map-viewport', stored)
      expect(loadViewport()).toBeNull()
    },
  )

  it('works without browser storage', () => {
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new DOMException('blocked', 'SecurityError')
    })
    expect(() => saveViewport(viewport)).not.toThrow()
  })
})
