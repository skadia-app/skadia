import { describe, expect, it } from 'vitest'
import { multisportSummitPois, resolveTrackSummaryPoiCoords, summitPoisFromTrackSummary } from '../highlightedPois'
import type { ActivityTrackSummary, TrackSummaryGeoTagItem } from '@/api/trackSummary'
import type { StreamPoint } from '@/api/types'

const gpsStreams: Array<StreamPoint & { lat: number; lng: number }> = [
  { time: '2026-01-01T00:00:00Z', lat: 1.0, lng: 1.0 },
  { time: '2026-01-01T00:01:00Z', lat: 1.5, lng: 1.5 },
  { time: '2026-01-01T00:02:00Z', lat: 2.0, lng: 2.0 },
]

describe('resolveTrackSummaryPoiCoords', () => {
  it('uses the stored GeoTag coordinates even when track_pos is present', () => {
    const item: TrackSummaryGeoTagItem = {
      id: 'synthetic-peak',
      category: 'summit',
      name: 'Synthetic Peak',
      osm_type: null,
      osm_id: null,
      lat: 3.25,
      lng: 4.75,
      ele_m: 1000,
      dist_m: 66,
      track_pos: 0.5,
    }

    expect(resolveTrackSummaryPoiCoords(item, gpsStreams)).toEqual({
      lat: 3.25,
      lng: 4.75,
    })
  })

  it('falls back to track_pos only when a legacy summary item has no coordinates', () => {
    const item: TrackSummaryGeoTagItem = {
      id: 'summit-legacy',
      category: 'summit',
      name: 'Legacy Synthetic Peak',
      osm_type: null,
      osm_id: null,
      lat: null,
      lng: null,
      ele_m: null,
      dist_m: null,
      track_pos: 0.5,
    }

    expect(resolveTrackSummaryPoiCoords(item, gpsStreams)).toEqual({
      lat: 1.5,
      lng: 1.5,
    })
  })
})

function summitItem(overrides: Partial<TrackSummaryGeoTagItem>): TrackSummaryGeoTagItem {
  return {
    id: 'tag-1',
    category: 'summit',
    name: 'Synthetic Peak',
    osm_type: 'N',
    osm_id: 100,
    lat: 3,
    lng: 4,
    ele_m: 1200,
    dist_m: 20,
    track_pos: 0.4,
    ...overrides,
  }
}

function summaryWith(summits: TrackSummaryGeoTagItem[] | null): ActivityTrackSummary {
  return { summits } as ActivityTrackSummary
}

describe('summitPoisFromTrackSummary', () => {
  it('maps summits and passes and skips items without a position', () => {
    const summary = summaryWith([
      summitItem({ id: 'a' }),
      summitItem({ id: 'b', category: 'pass', name: 'Synthetic Pass', osm_id: 101 }),
      summitItem({ id: 'c', lat: null, lng: null, track_pos: null, osm_id: 102 }),
    ])

    expect(summitPoisFromTrackSummary(summary, gpsStreams)).toEqual([
      {
        id: 'summary-summit-a',
        category: 'summit',
        name: 'Synthetic Peak',
        lat: 3,
        lng: 4,
        trackPos: 0.4,
        distM: 20,
        eleM: 1200,
      },
      {
        id: 'summary-pass-b',
        category: 'pass',
        name: 'Synthetic Pass',
        lat: 3,
        lng: 4,
        trackPos: 0.4,
        distM: 20,
        eleM: 1200,
      },
    ])
  })

  it('returns nothing for a summary without summits', () => {
    expect(summitPoisFromTrackSummary(summaryWith(null), gpsStreams)).toEqual([])
  })
})

describe('multisportSummitPois', () => {
  it('tags each summit with the sub-activity it belongs to', () => {
    const pois = multisportSummitPois([
      { activityId: 'child-1', summary: summaryWith([summitItem({ id: 'a', osm_id: 1 })]), gpsStreams },
      {
        activityId: 'child-2',
        summary: summaryWith([summitItem({ id: 'b', osm_id: 2, category: 'pass' })]),
        gpsStreams,
      },
    ])

    expect(pois.map(p => [p.id, p.category, p.activityIds])).toEqual([
      ['summary-summit-a', 'summit', ['child-1']],
      ['summary-pass-b', 'pass', ['child-2']],
    ])
  })

  it('shows a summit reached in two sub-activities once and lists both', () => {
    const pois = multisportSummitPois([
      { activityId: 'child-1', summary: summaryWith([summitItem({ id: 'a' })]), gpsStreams },
      { activityId: 'child-2', summary: summaryWith([summitItem({ id: 'b' })]), gpsStreams },
    ])

    expect(pois).toHaveLength(1)
    expect(pois[0].id).toBe('summary-summit-a')
    expect(pois[0].activityIds).toEqual(['child-1', 'child-2'])
  })

  it('keeps summits without an OSM identity apart', () => {
    const pois = multisportSummitPois([
      {
        activityId: 'child-1',
        summary: summaryWith([summitItem({ id: 'a', osm_type: null, osm_id: null })]),
        gpsStreams,
      },
      {
        activityId: 'child-2',
        summary: summaryWith([summitItem({ id: 'b', osm_type: null, osm_id: null })]),
        gpsStreams,
      },
    ])

    expect(pois).toHaveLength(2)
  })

  it('uses the sub-activity streams for the track position fallback and skips missing summaries', () => {
    const pois = multisportSummitPois([
      { activityId: 'child-1', summary: undefined, gpsStreams },
      {
        activityId: 'child-2',
        summary: summaryWith([summitItem({ id: 'a', lat: null, lng: null, track_pos: 1 })]),
        gpsStreams,
      },
    ])

    expect(pois).toHaveLength(1)
    expect(pois[0]).toMatchObject({ lat: 2, lng: 2, activityIds: ['child-2'] })
  })
})
