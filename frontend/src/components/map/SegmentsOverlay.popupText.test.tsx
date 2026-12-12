import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { expectMarkupNameAsText, MARKUP_NAME } from '@/test/markupText'

const popupHtml = vi.hoisted(() => [] as string[])

vi.mock('@/lib/maplibre', () => ({
  Popup: class {
    setLngLat() {
      return this
    }
    setHTML(html: string) {
      popupHtml.push(html)
      return this
    }
    addTo() {
      return this
    }
    remove() {}
  },
}))

vi.mock('@/api/segments', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/segments')>()),
  fetchSegments: vi.fn(() =>
    Promise.resolve({
      segments: [
        {
          id: 'segment-1',
          name: MARKUP_NAME,
          course_kind: 'line',
          segment_type: 'standard',
          sport_group: 'bike',
          track_geojson: JSON.stringify({
            type: 'LineString',
            coordinates: [
              [10.5, 46.5],
              [10.51, 46.51],
            ],
          }),
        },
      ],
      has_more: false,
    }),
  ),
}))

import { SegmentsOverlay, segmentNamePopupHtml } from './SegmentsOverlay'

type Handler = (event: unknown) => void

function fakeMap() {
  const handlers: Array<{ event: string; layer?: string; cb: Handler }> = []
  const layers = new Set<string>()
  const sources = new Set<string>()
  const map = {
    handlers,
    getBounds: () => ({ getWest: () => 10, getSouth: () => 46, getEast: () => 11, getNorth: () => 47 }),
    getStyle: () => ({ version: 8 }),
    getCanvas: () => ({ style: { cursor: '' } }),
    on: (event: string, layerOrCb: string | Handler, maybeCb?: Handler) => {
      if (typeof layerOrCb === 'function') handlers.push({ event, cb: layerOrCb })
      else if (maybeCb) handlers.push({ event, layer: layerOrCb, cb: maybeCb })
    },
    off: () => {},
    addSource: (id: string) => sources.add(id),
    getSource: (id: string) => (sources.has(id) ? {} : undefined),
    removeSource: (id: string) => sources.delete(id),
    addLayer: (layer: { id: string }) => layers.add(layer.id),
    getLayer: (id: string) => (layers.has(id) ? { id } : undefined),
    removeLayer: (id: string) => layers.delete(id),
    moveLayer: () => {},
  }
  return map
}

function hover(map: ReturnType<typeof fakeMap>, layer: string, properties: Record<string, unknown>) {
  const handler = map.handlers.find(h => h.event === 'mouseenter' && h.layer === layer)
  expect(handler).toBeDefined()
  handler!.cb({
    lngLat: { lng: 10.5, lat: 46.5 },
    features: [{ properties, geometry: { type: 'Point', coordinates: [10.5, 46.5] } }],
  })
  return popupHtml.at(-1) ?? ''
}

describe('SegmentsOverlay popup text', () => {
  it('shows segment names with markup as text in every hover popup', async () => {
    await i18n.changeLanguage('en')
    const map = fakeMap()
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <SegmentsOverlay map={map as never} enabled styleVersion={1} />
        </QueryClientProvider>
      </MemoryRouter>,
    )
    await waitFor(() => expect(map.handlers.some(h => h.layer === 'segments-overlay-lines')).toBe(true))

    const props = { id: 'segment-1', name: MARKUP_NAME, effort_count: 2, segment_type: 'standard' }
    expectMarkupNameAsText(hover(map, 'segments-overlay-lines', props))
    expectMarkupNameAsText(hover(map, 'segments-overlay-dots', props))
    expectMarkupNameAsText(hover(map, 'segments-overlay-checkpoint-points', props))
  })

  it('builds the name-only popup used by the map page as text', () => {
    expectMarkupNameAsText(segmentNamePopupHtml(MARKUP_NAME))
  })
})
