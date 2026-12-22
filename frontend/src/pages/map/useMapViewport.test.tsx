import { act, renderHook } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { StoredViewport } from '@/lib/mapViewport'
import { useMapViewport } from './useMapViewport'

const mocks = vi.hoisted(() => ({
  stored: null as StoredViewport | null,
  save: vi.fn(),
  fallback: false,
  setTheme: vi.fn(),
}))
vi.mock('@/lib/mapViewport', async importOriginal => ({
  ...(await importOriginal<typeof import('@/lib/mapViewport')>()),
  loadViewport: () => mocks.stored,
  createViewportWriter: () => mocks.save,
}))
vi.mock('@/lib/mapDefaults', () => ({ loadDefaultBaseStyle: () => 'osm' }))
vi.mock('@/lib/theme', () => ({ useTheme: () => ({ theme: 'light', setTheme: mocks.setTheme }) }))
vi.mock('@/hooks/useBaseMapStyle', () => ({
  useBaseMapStyle: ({ selectedKey }: { selectedKey: string }) => ({
    layer: { key: mocks.fallback ? 'offline' : selectedKey },
    isFallbackActive: mocks.fallback,
  }),
}))
vi.mock('@/lib/mapTerraIncognita', () => ({ removeTerraIncognitaLayers: vi.fn() }))
vi.mock('./activityLayers', () => ({ removeOverlayLayers: vi.fn() }))

const saved: StoredViewport = { center: [10, 50], zoom: 8.2, viewMode: 'heatmap', baseStyle: 'personal:one' }

describe('map viewport preferences', () => {
  beforeEach(() => {
    mocks.stored = { ...saved, center: [...saved.center] }
    mocks.fallback = false
    mocks.setTheme.mockReset()
    mocks.save.mockReset().mockImplementation((viewport: StoredViewport) => {
      mocks.stored = viewport
    })
  })

  it('hydrates camera and explicit preferences without resaving them on mount', () => {
    const { result } = renderHook(useMapViewport)
    expect(result.current.savedViewport).toEqual(saved)
    expect(result.current.baseStyle).toBe('personal:one')
    expect(result.current.viewMode).toBe('heatmap')
    expect(result.current.getViewportSnapshot()).toEqual(saved)
    expect(mocks.save).not.toHaveBeenCalled()
  })

  it('saves explicit layer and view choices but not a temporary offline fallback', () => {
    const { result, rerender } = renderHook(useMapViewport)
    mocks.fallback = true
    rerender()
    expect(result.current.baseStyle).toBe('personal:one')
    expect(result.current.getViewportSnapshot().baseStyle).toBe('personal:one')
    expect(mocks.save).not.toHaveBeenCalled()
    act(() => result.current.setBaseStyle('personal:two'))
    expect(mocks.stored).toEqual({ ...saved, baseStyle: 'personal:two' })
    act(() => result.current.setViewMode('off'))
    expect(mocks.stored).toEqual({ ...saved, baseStyle: 'personal:two', viewMode: 'off' })
    expect(result.current.getViewportSnapshot().baseStyle).toBe('personal:two')
  })

  it('persists a deliberate preference before the first camera movement without writing initial defaults', () => {
    mocks.stored = null
    const { result } = renderHook(useMapViewport)
    expect(mocks.save).not.toHaveBeenCalled()
    act(() => result.current.setViewMode('off'))
    expect(mocks.stored).toEqual({ center: [10.45, 51.16], zoom: 6, viewMode: 'off', baseStyle: 'osm' })
  })
})
