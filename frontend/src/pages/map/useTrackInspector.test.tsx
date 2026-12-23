import { act, renderHook, waitFor } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import { fetchTrackPreviews, type TrackPreviewItem } from '@/api/heatmap'
import type { MapFilterState } from '@/lib/mapFilterState'
import type { MapRef } from './mapRef'
import { useTrackInspector } from './useTrackInspector'

vi.mock('@/api/heatmap', () => ({ fetchTrackPreviews: vi.fn() }))

// The primary recording of a group stands for its hit recordings and may have
// no line on the map itself.
it('highlights the hit tracks of an item instead of the item', async () => {
  vi.mocked(fetchTrackPreviews).mockResolvedValue({
    items: [
      { id: 'primary', track_ids: ['watch', 'phone'] } as TrackPreviewItem,
      { id: 'other', track_ids: ['other'] } as TrackPreviewItem,
    ],
    total: 2,
  })
  const handlers = new Map<string, (event: unknown) => void>()
  const map = {
    on: (type: string, handler: (event: unknown) => void) => handlers.set(type, handler),
    off: vi.fn(),
    getLayer: (id: string) => (id === 'heatmap-lines' ? {} : undefined),
    getCanvas: () => ({ style: {} }),
    queryRenderedFeatures: () => ['watch', 'phone', 'other'].map(id => ({ properties: { activity_id: id } })),
  }
  const setHighlightedTrackIds = vi.fn()
  const mapRef = { current: map } as unknown as MapRef
  const filters = {} as MapFilterState
  const { result } = renderHook(() =>
    useTrackInspector({
      mapRef,
      styleVersion: 1,
      enabled: true,
      filters,
      teleportThresholdM: 0,
      setHighlightedTrackIds,
    }),
  )

  const point = { x: 10, y: 10 }
  act(() => {
    handlers.get('mousedown')!({ point, originalEvent: { button: 0 } })
    handlers.get('click')!({ point })
  })
  await waitFor(() => expect(result.current?.items).toHaveLength(2))

  act(() => result.current!.onActiveActivityChange('primary'))
  expect(setHighlightedTrackIds).toHaveBeenLastCalledWith(['watch', 'phone'])
  act(() => result.current!.onActiveActivityChange(null))
  expect(setHighlightedTrackIds).toHaveBeenLastCalledWith([])
})
