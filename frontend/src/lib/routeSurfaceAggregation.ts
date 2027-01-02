import type { RouteSegment } from '@/api/routes'
import { haversineM } from '@/lib/geoUtils'

// ─── Types ────────────────────────────────────────────────────────────────────

export interface RouteSubSegment {
  walking_min_per_km?: number
  ascent_m_per_km?: number
  from_idx: number
  to_idx: number
  from_dist_m?: number // NEW — optional for backward-compat with pre-Phase-1 DB entries
  to_dist_m?: number // NEW — required for Phase 4 chart hover (surface/highway tooltip via dist-axis lookup)
  highway: string
  surface: string
  sac_scale?: string
  mtb_scale?: string
  tracktype?: string
  osm_way_id?: number
  // F26
  mtb_scale_uphill?: string
  via_ferrata_scale?: string
  trail_visibility?: string
}

// Typical recreational speeds on level ground and sustained climbing rates.
// Allow less progress with luggage or on technical terrain. Descents get no
// speed bonus because the route does not tell us how fast they can be ridden.
const ridingRates: Record<string, { kmPerHour: number; climbMPerHour: number }> = {
  mtb: { kmPerHour: 12, climbMPerHour: 500 },
  trekking: { kmPerHour: 18, climbMPerHour: 450 },
  gravel: { kmPerHour: 20, climbMPerHour: 600 },
  road: { kmPerHour: 25, climbMPerHour: 750 },
}

const isFerry = (way: RouteSubSegment) => way.highway === 'ferry'

/** The distance on ferries, which the estimated time leaves out. */
export function ferryMeters(legs: readonly Pick<RouteSegment, 'sub_segments'>[]): number {
  return legs
    .flatMap(leg => leg.sub_segments ?? [])
    .filter(isFerry)
    .reduce((sum, way) => sum + ((way.to_dist_m ?? 0) - (way.from_dist_m ?? 0)), 0)
}

function minutesPerKm(way: RouteSubSegment, profile: string) {
  if (profile === 'hiking' || way.highway === 'steps') return way.walking_min_per_km
  const ascent = way.ascent_m_per_km
  if (ascent == null || ascent < 0) return
  const rate = ridingRates[profile]
  // Horizontal and vertical progress happen together. The slower component
  // dominates without a sudden change of pace at a particular gradient.
  return 60 * Math.hypot(1 / rate.kmPerHour, ascent / rate.climbMPerHour)
}

type TimedLeg = Pick<RouteSegment, 'mode' | 'distance_m' | 'total_distance_m' | 'sub_segments' | 'geometry'>

// The own travel time. Nobody knows how long the wait for a ferry and the
// crossing take, so the result names the ferry instead.
function legMinutes(leg: TimedLeg, profile: string) {
  if (leg.mode !== 'routed' || !leg.sub_segments?.length) return
  let covered = 0
  let onBoard = 0
  let duration = 0
  let last = 0
  for (const way of leg.sub_segments) {
    const { from_dist_m: start, to_dist_m: end } = way
    if (start == null || end == null || end < start || way.from_idx !== last) return
    last = way.to_idx
    const distance = end - start
    if (isFerry(way)) {
      onBoard += distance
      continue
    }
    const pace = minutesPerKm(way, profile)
    if (!pace || pace <= 0) return
    duration += distance * pace
    covered += distance
  }
  if (leg.geometry && last !== leg.geometry.coordinates.length - 1) return
  if (covered <= 0) return onBoard > 0 ? 0 : undefined

  return ((duration / covered) * Math.max(0, (leg.total_distance_m ?? leg.distance_m) - onBoard)) / 1000
}

export function estimatedRouteMinutes(legs: readonly TimedLeg[], profile: string): number | undefined {
  if (profile !== 'hiking' && !Object.hasOwn(ridingRates, profile)) return
  let minutes = 0
  for (const leg of legs) {
    const duration = legMinutes(leg, profile)
    if (duration == null) return
    minutes += duration
  }
  return minutes > 0 && Number.isFinite(minutes) ? Math.max(1, Math.round(minutes)) : undefined
}

export interface RouteSurfaceData {
  subSegments: RouteSubSegment[]
  totalDistanceM: number
}

// ─── Public API ───────────────────────────────────────────────────────────────

export interface SubSegmentWithDistance {
  highway: string
  surface: string
  distanceM: number
}

/**
 * Compute per-sub-segment distances from GeoJSON coordinates.
 *
 * Sums Haversine distances between consecutive coordinates within
 * each sub-segment's [from_idx, to_idx] range (inclusive).
 *
 * @param coordinates - GeoJSON coordinate array: [lon, lat] or [lon, lat, ele]
 * @param subSegments - Sub-segment descriptors from BadRouter properties.segments
 */
export function computeSubSegmentDistances(
  coordinates: number[][],
  subSegments: RouteSubSegment[],
): SubSegmentWithDistance[] {
  return subSegments.map(seg => {
    const start = Math.max(0, seg.from_idx)
    const end = Math.min(coordinates.length - 1, seg.to_idx)
    let distanceM = 0
    for (let i = start; i < end; i++) {
      distanceM += haversineM(coordinates[i][1], coordinates[i][0], coordinates[i + 1][1], coordinates[i + 1][0])
    }
    return {
      highway: seg.highway,
      surface: seg.surface,
      distanceM,
    }
  })
}

export interface AggregatedSegment {
  key: string
  distanceM: number
  percentage: number
}

/**
 * Aggregate sub-segments by highway type or surface.
 * Returns entries sorted by distance descending, with percentage of total.
 *
 * @param segments - Output of computeSubSegmentDistances
 * @param field    - 'highway' or 'surface'
 */
export function aggregateByField(
  segments: SubSegmentWithDistance[],
  field: 'highway' | 'surface',
): AggregatedSegment[] {
  const totals = new Map<string, number>()
  for (const seg of segments) {
    const key = seg[field] || 'unknown'
    totals.set(key, (totals.get(key) ?? 0) + seg.distanceM)
  }

  const totalDistanceM = [...totals.values()].reduce((a, b) => a + b, 0)

  return [...totals.entries()]
    .map(([key, distanceM]) => ({
      key,
      distanceM,
      percentage: totalDistanceM > 0 ? (distanceM / totalDistanceM) * 100 : 0,
    }))
    .sort((a, b) => b.distanceM - a.distanceM)
}
