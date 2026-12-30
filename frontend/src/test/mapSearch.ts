import type { MapSearchDetail, MapSearchItem, MapSearchPage } from '@/api/mapSearch'

function item(id: string): MapSearchItem {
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

export function page(ids: string[], overrides: Partial<MapSearchPage> = {}): MapSearchPage {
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
