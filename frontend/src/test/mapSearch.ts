import { vi } from 'vitest'
import type { MapSearchDetail, OutingItem, MapSearchPage, OutingTotals, PassageItem } from '@/api/mapSearch'

function item(id: string): OutingItem {
  return {
    id,
    title: id,
    started_at: '2026-03-20T08:30:00Z',
    sport_type: 'cycling',
    is_electric: false,
    is_indoor: false,
    is_virtual: false,
    has_gps: true,
    distance_m: 1234,
    elevation_gain_m: 0,
    moving_time_s: 0,
    elapsed_time_s: 600,
    track_ids: ['other'],
    tags: [],
    photo_count: 0,
    sports: [{ sport_type: 'hiking', is_electric: false }],
  }
}

type AreaPage = MapSearchPage & { totals: OutingTotals; items: OutingItem[] }

export function page(ids: string[], overrides: Partial<AreaPage> = {}): AreaPage {
  return {
    revision: 'current',
    total: ids.length,
    items: ids.map(item),
    limit: 50,
    offset: 0,
    next_offset: null,
    incomplete: false,
    totals: {
      first_started_at: '2025-01-01T10:00:00Z',
      last_started_at: '2026-03-20T08:30:00Z',
      distance_m: { sum: 90000, count: 2 },
      elevation_gain_m: { sum: null, count: 0 },
      duration_s: { sum: 0, count: 1 },
      elapsed_fallback_count: 1,
    },
    ...overrides,
  }
}

export function detail(id: string): MapSearchDetail {
  return {
    id,
    bbox: [-179, 10, 179, 11],
    incomplete: false,
    lines: [
      {
        track_id: 'other',
        geometry: {
          type: 'MultiLineString',
          coordinates: [
            [
              [179, 10],
              [179.5, 11],
            ],
            [
              [-179.5, 11],
              [-179, 10],
            ],
          ],
        },
      },
    ],
  }
}

export function passage(occurrence: number, direction: PassageItem['direction'] = 'forward'): PassageItem {
  return {
    id: (direction === 'forward' ? 'a' : 'b') + String(occurrence).padStart(63, '0'),
    passage_revision: String(occurrence).padStart(64, 'c'),
    outing_id: '00000000-0000-4000-8000-000000000001',
    title: null,
    display_title: 'Morning loop',
    started_at: `2026-03-20T23:0${occurrence}:30Z`,
    ended_at: `2026-03-20T23:0${occurrence + 1}:45Z`,
    timezone: 'Europe/Berlin',
    sport_type: 'cycling',
    is_electric: true,
    duration_s: 75,
    distance_m: occurrence === 1 ? null : 456,
    elevation_gain_m: occurrence === 1 ? null : 0,
    occurrence,
    direction,
  }
}

export function passagePage(items: PassageItem[], overrides: Partial<MapSearchPage> = {}): MapSearchPage {
  const total = overrides.total ?? items.length
  return {
    revision: 'checked',
    total,
    counts: items[0]?.direction === 'reverse' ? { forward: 0, reverse: total } : { forward: total, reverse: 0 },
    limit: 50,
    offset: 0,
    next_offset: null,
    incomplete: false,
    items,
    ...overrides,
  }
}

export function searchLayerFixture(initialIds: string[] = []) {
  const layers = new Set(initialIds)
  const sources = new Set(initialIds)
  const map = {
    getLayer: (id: string) => layers.has(id),
    getSource: (id: string) => sources.has(id),
    addLayer: vi.fn(({ id }: { id: string }) => layers.add(id)),
    removeLayer: vi.fn((id: string) => layers.delete(id)),
    addSource: vi.fn((id: string) => sources.add(id)),
    removeSource: vi.fn((id: string) => sources.delete(id)),
    getLayersOrder: () => Array.from(layers),
    on: vi.fn(),
    off: vi.fn(),
  }
  return { map, layers, sources }
}
