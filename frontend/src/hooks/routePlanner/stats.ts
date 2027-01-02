import type { CoordRange, PassedSummit, PlannedRoute, RouteSegment, RouteSuggestion } from '@/api/routes'
import { appendCoordinates, isDrawn, segmentsInWaypointOrder } from './geometry'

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

/** The key of the leg between two waypoints. */
export const pairKey = (fromId: string, toId: string) => `${fromId}:${toId}`

export function segmentKey(seg: RouteSegment): string {
  return pairKey(seg.from_waypoint, seg.to_waypoint)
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
  if (enrichment?.enrichment_version !== 1 || !enrichmentKeys.some(key => key in enrichment)) return null
  return { ...enrichmentFields(enrichment), coordinates: [] }
}

export function routeStatsForLoadedRoute(route: PlannedRoute): RouteStats | null {
  const stats = deserializeRouteStats(route.enrichment)
  if (!stats) return null
  return { ...stats, coordinates: joinedCoordinates(segmentsInWaypointOrder(route.segments, route.waypoints)) }
}

function joinedCoordinates(ordered: RouteSegment[]): number[][] {
  const coordinates: number[][] = []
  for (const segment of ordered) appendCoordinates(coordinates, segment.geometry?.coordinates)
  return coordinates
}

/**
 * Way details of the whole route after neighbouring segments got another line.
 * Those of the replaced line go, and the later ranges move with their line.
 */
export function withReplacedLine(stats: RouteStats, before: RouteSegment[], after: RouteSegment[]): RouteStats {
  const isSame = (a?: RouteSegment, b?: RouteSegment) => a !== undefined && b !== undefined && a.geometry === b.geometry
  const shorter = Math.min(before.length, after.length)
  let first = 0
  while (first < shorter && isSame(before[first], after[first])) first++
  if (first === before.length && first === after.length) return stats
  let same = 0
  while (same < shorter - first && isSame(before.at(-1 - same), after.at(-1 - same))) same++

  const coordinates = joinedCoordinates(after)
  const startIdx = joinedCoordinates(before.slice(0, first)).length - 1
  const endIdx = joinedCoordinates(before.slice(0, before.length - same)).length - 1
  const shift = coordinates.length - joinedCoordinates(before).length
  // Neighbouring lines and ranges share a vertex.
  const move = (ranges: CoordRange[]) =>
    ranges.flatMap(({ from, to }) => {
      if (to <= startIdx) return [{ from, to }]
      if (from >= endIdx) return [{ from: from + shift, to: to + shift }]
      const isBefore = from < startIdx
      const isAfter = to > endIdx
      return [
        ...(isBefore ? [{ from, to: startIdx }] : []),
        ...(isAfter ? [{ from: endIdx + shift, to: to + shift }] : []),
      ]
    })
  const moveAll = <T extends RangeMap | null>(map: T) =>
    map && Object.fromEntries(Object.entries(map).map(([key, ranges]) => [key, move(ranges)]))

  // Drawings have no way details, but count for the shares.
  const lengthOf = (segments: RouteSegment[]) => segments.reduce((sum, segment) => sum + segment.distance_m, 0)
  const isDrawing = after.slice(first, after.length - same).every(isDrawn)
  const scale = isDrawing ? lengthOf(before) / (lengthOf(after) || 1) : 1
  const share = (pct: number | null) => pct && Math.min(1, pct * scale)
  return {
    ...stats,
    coordinates,
    forest_pct: share(stats.forest_pct),
    protected_pct: share(stats.protected_pct),
    forest_ranges: stats.forest_ranges && move(stats.forest_ranges),
    protected_ranges: stats.protected_ranges && move(stats.protected_ranges),
    sac_ranges: moveAll(stats.sac_ranges),
    mtb_ranges: moveAll(stats.mtb_ranges),
    vf_ranges: moveAll(stats.vf_ranges),
    vf_unknown_ranges: stats.vf_unknown_ranges && move(stats.vf_unknown_ranges),
  }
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

  for (const segment of segments) {
    // Index zero of a segment is the end of the line so far.
    const offset = Math.max(0, coordinates.length - 1)
    appendCoordinates(coordinates, segment.geometry?.coordinates)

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
