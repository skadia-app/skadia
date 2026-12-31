import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { expect, it, vi } from 'vitest'
import { fetchGeoNoticeStatus, type GeoNoticeStatus } from '@/api/geoNotices'
import type { MapOverlayState } from '@/lib/mapFilterState'
import { TRAIL_CLOSURES } from '@/lib/trailClosures'
import type { MapRef } from './mapRef'
import { useTrailClosures } from './useTrailClosures'

vi.mock('@/api/geoNotices', () => ({ fetchGeoNoticeStatus: vi.fn() }))
vi.mock('@/hooks/useSystemLayerVisibility', () => ({
  useSystemLayerVisibility: () => ({ visibility: () => ({ enabled: true }) }),
}))
vi.mock('./mapLayerOrder', () => ({ reconcileMapLayerOrder: vi.fn() }))

const status = (tile_state: string): GeoNoticeStatus => ({
  server_time: '2030-01-05T11:00:00Z',
  tile_state,
  sources: [],
})

function fakeMap() {
  // Like the real one, which has no `tiles` of its own until it has loaded.
  let tiles: string[] = []
  const source = { serialize: () => ({ tiles }), setTiles: vi.fn((next: string[]) => (tiles = next)) }
  const layers = new Set<string>()
  const known = new Set<string>()
  return {
    source,
    layers,
    style: {},
    hasImage: () => true,
    getSource: (id: string) => (known.has(id) ? source : undefined),
    addSource: vi.fn((id: string, added: { tiles: string[] }) => {
      known.add(id)
      tiles = added.tiles
    }),
    removeSource: vi.fn((id: string) => known.delete(id)),
    getLayer: (id: string) => layers.has(id) || undefined,
    addLayer: ({ id }: { id: string }) => layers.add(id),
    removeLayer: (id: string) => layers.delete(id),
    setFilter: vi.fn(),
    setLayoutProperty: vi.fn(),
    setPaintProperty: vi.fn(),
    getCanvas: () => ({ style: {} }),
    on: vi.fn(),
    off: vi.fn(),
  }
}

it('replaces the tiles of a new state without taking the layers away', async () => {
  vi.mocked(fetchGeoNoticeStatus).mockResolvedValueOnce(status('first')).mockResolvedValue(status('second'))
  const client = new QueryClient()
  const map = fakeMap()
  const mapRef = { current: map } as unknown as MapRef
  const applyOrderRef = { current: [] } as never
  const { unmount } = renderHook(
    () =>
      useTrailClosures({
        mapRef,
        styleVersion: 1,
        overlayState: { showTrailClosures: true, showClimbingClosures: false } as MapOverlayState,
        applyOrderRef,
        clickable: true,
      }),
    {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    },
  )
  await waitFor(() => expect(map.source.serialize().tiles[0]).toContain('state=first'))
  expect(map.source.setTiles).not.toHaveBeenCalled()

  await act(() => client.invalidateQueries({ queryKey: ['geo-notices'] }))
  await waitFor(() => expect(map.source.serialize().tiles[0]).toContain('state=second'))
  expect(map.addSource).toHaveBeenCalledOnce()
  expect(map.removeSource).not.toHaveBeenCalled()

  unmount()
  expect(map.removeSource).toHaveBeenCalledExactlyOnceWith(TRAIL_CLOSURES)
  expect(map.layers.size).toBe(0)
})
