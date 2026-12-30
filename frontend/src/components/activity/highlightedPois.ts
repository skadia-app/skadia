import type { ActivityTrackSummary, TrackSummaryGeoTagItem, TrackSummaryWaterItem } from '@/api/trackSummary'
import type { StreamPoint } from '@/api/types'

export type HighlightedPoiCategory = 'summit' | 'pass' | 'still_water' | 'flowing_water' | 'settlement'
export type HighlightedPoiHoverKind = 'summit' | 'water' | 'settlement'

export interface HighlightedPoi {
  id: string
  category: HighlightedPoiCategory
  name: string
  lat: number
  lng: number
  trackPos: number | null
  distM: number | null
  eleM: number | null
}

/** A summit or pass of a multisport activity, tagged with the sub-activities that reach it. */
export interface MultisportSummitPoi extends HighlightedPoi {
  activityIds: string[]
}

type GpsStreamPoint = StreamPoint & { lat: number; lng: number }

export function resolveTrackSummaryPoiCoords(
  item: TrackSummaryGeoTagItem | TrackSummaryWaterItem,
  gpsStreams: GpsStreamPoint[],
): { lat: number; lng: number } | null {
  if (item.lat != null && item.lng != null) return { lat: item.lat, lng: item.lng }

  if (item.track_pos != null && gpsStreams.length > 0) {
    const idx = Math.max(0, Math.min(gpsStreams.length - 1, Math.round(item.track_pos * (gpsStreams.length - 1))))
    const point = gpsStreams[idx]
    if (point) return { lat: point.lat, lng: point.lng }
  }

  return null
}

export function trackSummaryPoiFromItem(
  item: TrackSummaryGeoTagItem,
  gpsStreams: GpsStreamPoint[],
  id: string,
  category: HighlightedPoiCategory,
): HighlightedPoi | null {
  const coords = resolveTrackSummaryPoiCoords(item, gpsStreams)
  if (!coords) return null
  return {
    id,
    category,
    name: item.name,
    lat: coords.lat,
    lng: coords.lng,
    trackPos: item.track_pos,
    distM: item.dist_m,
    eleM: item.ele_m,
  }
}

function summitPoiFromItem(item: TrackSummaryGeoTagItem, gpsStreams: GpsStreamPoint[]): HighlightedPoi | null {
  const category = item.category === 'pass' ? 'pass' : 'summit'
  return trackSummaryPoiFromItem(item, gpsStreams, `summary-${category}-${item.id}`, category)
}

/** Summits and passes of a track summary, in summary order. */
export function summitPoisFromTrackSummary(
  summary: ActivityTrackSummary,
  gpsStreams: GpsStreamPoint[],
): HighlightedPoi[] {
  const pois: HighlightedPoi[] = []
  for (const item of summary.summits ?? []) {
    const poi = summitPoiFromItem(item, gpsStreams)
    if (poi) pois.push(poi)
  }
  return pois
}

export interface MultisportSummitSource {
  activityId: string
  summary: ActivityTrackSummary | undefined
  gpsStreams: GpsStreamPoint[]
}

/**
 * Summits and passes of all sub-activities of a multisport activity. A summit
 * reached in more than one sub-activity (same OSM object) is kept once, at the
 * position from the first sub-activity, and lists every sub-activity reaching it.
 */
export function multisportSummitPois(sources: MultisportSummitSource[]): MultisportSummitPoi[] {
  const byOsmKey = new Map<string, MultisportSummitPoi>()
  const pois: MultisportSummitPoi[] = []
  for (const { activityId, summary, gpsStreams } of sources) {
    for (const item of summary?.summits ?? []) {
      const poi = summitPoiFromItem(item, gpsStreams)
      if (!poi) continue
      const key =
        item.osm_type != null && item.osm_id != null ? `${item.osm_type}/${item.osm_id}/${poi.category}` : null
      const known = key ? byOsmKey.get(key) : undefined
      if (known) {
        if (!known.activityIds.includes(activityId)) known.activityIds.push(activityId)
        continue
      }
      const entry: MultisportSummitPoi = { ...poi, activityIds: [activityId] }
      if (key) byOsmKey.set(key, entry)
      pois.push(entry)
    }
  }
  return pois
}
