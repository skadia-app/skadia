import type { CoordRange, PassedSummit, PlannedRoute, RouteSegment, RouteSuggestion } from '@/api/routes'
import { segmentsInWaypointOrder } from './geometry'

const enrichmentKeys = [
  'forest_pct',
  'protected_pct',
  'forest_ranges',
  'protected_ranges',
  'sac_ranges',
  'mtb_ranges',
  'vf_ranges',
  'vf_unknown_ranges',
  'summits_passed',
] as const

type EnrichmentKey = (typeof enrichmentKeys)[number]
type Enrichment = { [K in EnrichmentKey]: NonNullable<RouteSuggestion[K]> | null }

export type RouteStats = Enrichment & {
  // Half-open ranges index the joined geometry, rebuilt on load.
  coordinates: number[][]
}

export function segmentKey(seg: RouteSegment): string {
  return `${seg.from_waypoint}:${seg.to_waypoint}`
}

// Live responses normalize absent fields to null. Stored v1 data preserves missing values as undefined.
function enrichmentFields(source: Partial<Record<EnrichmentKey, unknown>>, missing?: null): Enrichment {
  return Object.fromEntries(
    enrichmentKeys.map(key => [key, source[key] === undefined ? missing : source[key]]),
  ) as Enrichment
}

export function extractRouteStatsFromFeature(feature: GeoJSON.Feature | undefined): RouteStats | null {
  const props = feature?.properties
  if (!props || !enrichmentKeys.some(key => key in props)) return null
  const coordinates = (feature?.geometry as GeoJSON.LineString | undefined)?.coordinates ?? []
  return { ...enrichmentFields(props, null), coordinates }
}

export function statsFromSuggestion(s: RouteSuggestion, coordinates: number[][]): RouteStats {
  return { ...enrichmentFields(s, null), coordinates }
}

export function serializeRouteStats(stats: RouteStats): Record<string, unknown> {
  return enrichmentFields(stats)
}

export function deserializeRouteStats(enrichment: Record<string, unknown> | null | undefined): RouteStats | null {
  if (enrichment?.enrichment_version !== 1) return null
  return { ...enrichmentFields(enrichment), coordinates: [] }
}

function appendCoordinates(target: number[][], segment: RouteSegment, index: number) {
  const coords = segment.geometry?.coordinates ?? []
  // Every segment after the first repeats the junction at index zero.
  for (let i = index === 0 ? 0 : 1; i < coords.length; i++) target.push(coords[i])
}

export function routeStatsForLoadedRoute(route: PlannedRoute): RouteStats | null {
  const stats = deserializeRouteStats(route.enrichment)
  if (!stats) return null
  const sorted = segmentsInWaypointOrder(route.segments, route.waypoints)
  for (const [index, segment] of sorted.entries()) appendCoordinates(stats.coordinates, segment, index)
  return stats
}

function appendRanges(target: CoordRange[], ranges: CoordRange[] | null, offset: number) {
  if (!ranges) return
  for (const range of ranges) target.push({ from: range.from + offset, to: range.to + offset })
}

type RangeMap = Record<string, CoordRange[]>

function appendRangeMap(target: RangeMap, source: RangeMap | null, offset: number) {
  if (!source) return
  for (const [key, ranges] of Object.entries(source)) {
    target[key] ??= []
    appendRanges(target[key], ranges, offset)
  }
}

function summitKey(summit: PassedSummit): string {
  // Object types share numeric IDs. Older imports with zero IDs need a position fallback.
  return summit.osm_id > 0
    ? `${summit.osm_type ?? ''}${summit.osm_id}`
    : `${summit.lat.toFixed(5)},${summit.lng.toFixed(5)}`
}

export function mergeSegmentStatsForState(
  segments: RouteSegment[],
  cache: Record<string, RouteStats>,
): RouteStats | null {
  if (!segments.some(segment => cache[segmentKey(segment)])) return null

  let totalDist = 0
  let forestWeighted = 0
  let protectedWeighted = 0
  const sac: RangeMap = {}
  const mtb: RangeMap = {}
  const vf: RangeMap = {}
  const vfUnknown: CoordRange[] = []
  const forestRanges: CoordRange[] = []
  const protectedRanges: CoordRange[] = []
  const summits: PassedSummit[] = []
  const seenSummits = new Set<string>()
  const coordinates: number[][] = []

  for (const [index, segment] of segments.entries()) {
    // Shift by the number of coordinates already emitted, including the junction.
    const offset = coordinates.length
    appendCoordinates(coordinates, segment, index)

    // Segments without enrichment still contribute to the denominator.
    totalDist += segment.distance_m
    const stats = cache[segmentKey(segment)]
    if (!stats) continue
    if (stats.forest_pct != null) forestWeighted += stats.forest_pct * segment.distance_m
    if (stats.protected_pct != null) protectedWeighted += stats.protected_pct * segment.distance_m

    appendRangeMap(sac, stats.sac_ranges, offset)
    appendRangeMap(mtb, stats.mtb_ranges, offset)
    appendRangeMap(vf, stats.vf_ranges, offset)
    appendRanges(vfUnknown, stats.vf_unknown_ranges, offset)
    appendRanges(forestRanges, stats.forest_ranges, offset)
    appendRanges(protectedRanges, stats.protected_ranges, offset)
    for (const summit of stats.summits_passed ?? []) {
      const key = summitKey(summit)
      if (seenSummits.has(key)) continue
      seenSummits.add(key)
      summits.push(summit)
    }
  }

  return {
    forest_pct: totalDist > 0 ? forestWeighted / totalDist : null,
    protected_pct: totalDist > 0 ? protectedWeighted / totalDist : null,
    forest_ranges: forestRanges.length > 0 ? forestRanges : null,
    protected_ranges: protectedRanges.length > 0 ? protectedRanges : null,
    sac_ranges: Object.keys(sac).length > 0 ? sac : null,
    mtb_ranges: Object.keys(mtb).length > 0 ? mtb : null,
    vf_ranges: Object.keys(vf).length > 0 ? vf : null,
    vf_unknown_ranges: vfUnknown.length > 0 ? vfUnknown : null,
    summits_passed: summits.length > 0 ? summits : null,
    coordinates,
  }
}
