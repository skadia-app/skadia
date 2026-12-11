import { useState, useCallback, useEffect, useMemo, useRef } from 'react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import type {
  RouteWaypoint,
  RouteSegment,
  RouteSubSegment,
  PlannedRoute,
  RouteSuggestion,
  CoordRange,
  PassedSummit,
  RouteElevationPoint,
} from '@/api/routes'
import {
  createRoute,
  updateRoute,
  computeInternalRoute,
  computeRoute,
  getElevationProfile,
  legacyToRouteProfile,
  type ElevationPoint,
  getProfileDefaults as fetchProfileDefaults,
} from '@/api/routes'
import { getElevationAtVerticesChunked } from '@/api/elevation-chunked'
import { useCapabilities, CAPABILITIES_QUERY_KEY } from '@/hooks/useCapabilities'
import { needsMigration, migrateRouteCached } from './migrateRoute'
import type { ProfileConfig } from '@/lib/routingProfiles'
import { getProfileDefaults, cacheServerDefaults } from '@/lib/routingProfiles'
import { featureAvailable, featureReason, isFeatureUnavailableError } from '@/lib/deploymentCapabilities'
import { storeETagForPath } from '@/api/client'
import { useToast } from '@/lib/toast'
import { catmullRom, polylineDistanceM } from '@/lib/catmull-rom'
import { normalizeSportTuple } from '@/lib/sportTaxonomy'

// ─── Exported types ──────────────────────────────────────────────────────────

/** Identifies a segment by its from/to waypoint IDs. */
export type SegmentKey = { from: string; to: string }

/**
 * Why a routing request returned no route. Both routing endpoints answer a
 * failure with HTTP 200 and a top-level `status` instead of a
 * FeatureCollection: `no_route` (no way between the points), `no_data` (a
 * point lies where the server has no routing data), `brouter_unavailable`
 * (routing service not reachable), `timeout`, `error`. Unknown values and
 * answers without a usable line count as `error`.
 */
export type RoutingFailureStatus = 'no_route' | 'no_data' | 'brouter_unavailable' | 'timeout' | 'error'

const ROUTING_FAILURE_STATUSES: readonly RoutingFailureStatus[] = [
  'no_route',
  'no_data',
  'brouter_unavailable',
  'timeout',
  'error',
]

/** Outcome of a routing request that produced no route. */
export interface RoutingFailure {
  status: RoutingFailureStatus
  /**
   * `no_data` only: indices of the request points without routing data, in
   * request order (from = 0, vias from 1, to = last index).
   */
  pointIndices: number[]
}

function failureStatus(raw: unknown): RoutingFailureStatus {
  return ROUTING_FAILURE_STATUSES.includes(raw as RoutingFailureStatus) ? (raw as RoutingFailureStatus) : 'error'
}

/**
 * Reads a routing response: null when it carries a route (first feature with
 * a line of at least two points), otherwise why it failed. The `error` text of
 * a failure is diagnostic only and is not read.
 */
export function routingFailureOf(result: unknown): RoutingFailure | null {
  const body = (result ?? {}) as { status?: unknown; waypoints?: unknown; features?: unknown }
  if (typeof body.status === 'string') {
    const status = failureStatus(body.status)
    const pointIndices =
      status === 'no_data' && Array.isArray(body.waypoints)
        ? body.waypoints.filter((i): i is number => Number.isInteger(i) && i >= 0)
        : []
    return { status, pointIndices }
  }
  const feature = Array.isArray(body.features) ? (body.features[0] as GeoJSON.Feature | undefined) : undefined
  // Older answers carried the status on the first feature.
  const featureStatus = feature?.properties?.status
  if (typeof featureStatus === 'string') return { status: failureStatus(featureStatus), pointIndices: [] }
  const geometry = feature?.geometry
  if (geometry?.type !== 'LineString' || geometry.coordinates.length < 2) {
    return { status: 'error', pointIndices: [] }
  }
  return null
}

/** Router of the planner: the built-in one (BadRouter) or BRouter. */
export type RoutingEngine = 'badrouter' | 'brouter'

/**
 * A segment (or the saved line, from the first to the last waypoint) whose
 * routing request failed, with the affected waypoints and request points.
 */
export interface FailedRouteSegment {
  fromWaypointId: string
  toWaypointId: string
  noDataWaypointIds: string[]
  noDataPoints: [number, number][]
}

/**
 * Why the last route calculation failed, as shown in the planner panel.
 * - `routing`: a routing request failed. `engine` is the router that was
 *   asked. `source` is `segment` for a segment between two waypoints,
 *   `saved_route` when a loaded route's line could not be recomputed (the
 *   saved line stays; always with the built-in router). `segments` lists
 *   every failed segment of the calculation (several when one calculation
 *   found no data in several places); `fromWaypointId` / `toWaypointId` name
 *   the latest one. For `no_data`, `noDataWaypointIds` names the affected
 *   waypoints and `noDataPoints` holds every affected request point as
 *   [lat, lng], over all `segments`.
 * - `unavailable`: the router is not available (already announced by a toast).
 * - `message`: any other failure, with a translated message.
 */
export type RouteCalculationError =
  | {
      kind: 'routing'
      status: RoutingFailureStatus
      engine: RoutingEngine
      source: 'segment' | 'saved_route'
      fromWaypointId: string
      toWaypointId: string
      noDataWaypointIds: string[]
      noDataPoints: [number, number][]
      segments: FailedRouteSegment[]
    }
  | { kind: 'unavailable' }
  | { kind: 'message'; message: string }

type RoutingCalculationError = Extract<RouteCalculationError, { kind: 'routing' }>

/** The routing error of `segments` (at least one); the latest one names the error's own segment. */
function routingErrorOf(
  status: RoutingFailureStatus,
  engine: RoutingEngine,
  source: 'segment' | 'saved_route',
  segments: FailedRouteSegment[],
): RoutingCalculationError {
  const latest = segments[segments.length - 1]
  const seen = new Set<string>()
  const noDataPoints = segments
    .flatMap(seg => seg.noDataPoints)
    .filter(([lat, lng]) => {
      const key = `${lat},${lng}`
      if (seen.has(key)) return false
      seen.add(key)
      return true
    })
  return {
    kind: 'routing',
    status,
    engine,
    source,
    fromWaypointId: latest.fromWaypointId,
    toWaypointId: latest.toWaypointId,
    noDataWaypointIds: [...new Set(segments.flatMap(seg => seg.noDataWaypointIds))],
    noDataPoints,
    segments,
  }
}

/**
 * Builds the error of a failed routing request. `points` are the request
 * points in request order; `waypointIdAt` maps a request index to the
 * waypoint it stands for (undefined for points sampled from a line).
 */
function routingCalculationError(
  failure: RoutingFailure,
  engine: RoutingEngine,
  source: 'segment' | 'saved_route',
  from: RouteWaypoint,
  to: RouteWaypoint,
  points: [number, number][],
  waypointIdAt: (index: number) => string | undefined,
): RoutingCalculationError {
  const indices = failure.pointIndices.filter(i => i < points.length)
  const ids = indices.map(waypointIdAt).filter((id): id is string => id !== undefined)
  return routingErrorOf(failure.status, engine, source, [
    {
      fromWaypointId: from.id,
      toWaypointId: to.id,
      noDataWaypointIds: [...new Set(ids)],
      noDataPoints: indices.map(i => points[i]),
    },
  ])
}

/**
 * The error after the failure `next` of a segment: when the segments of one
 * calculation found no data in several places, `previous` (still shown, see
 * `_calculateSegment`) and `next` are one error that names every place, so
 * the link to the Daten tab covers them all. Any other failure replaces it.
 */
function withFailedSegment(
  previous: RouteCalculationError | null,
  next: RoutingCalculationError,
): RoutingCalculationError {
  if (
    previous?.kind !== 'routing' ||
    previous.source !== 'segment' ||
    next.source !== 'segment' ||
    previous.status !== 'no_data' ||
    next.status !== 'no_data' ||
    previous.engine !== next.engine
  ) {
    return next
  }
  const latest = next.segments[next.segments.length - 1]
  const earlier = previous.segments.filter(
    seg => !(seg.fromWaypointId === latest.fromWaypointId && seg.toWaypointId === latest.toWaypointId),
  )
  return routingErrorOf(next.status, next.engine, next.source, [...earlier, ...next.segments])
}

/** Options of a single segment calculation. */
interface SegmentCalculationOptions {
  /**
   * A waypoint of the segment moved since its line was computed. If the
   * calculation fails, the old line is removed: it no longer reaches the
   * waypoint, and keeping it would carry a wrong line into the map, the
   * distance, the elevation and a save.
   */
  endpointsMoved?: boolean
}

/**
 * The error without the failed segments that match `drop` (a segment that
 * was computed again, or no longer exists): null when none is left, the
 * error itself when none matches or it is no routing error.
 */
function errorWithoutSegments(
  err: RouteCalculationError | null,
  drop: (seg: FailedRouteSegment) => boolean,
): RouteCalculationError | null {
  if (err?.kind !== 'routing') return err
  const kept = err.segments.filter(seg => !drop(seg))
  if (kept.length === err.segments.length) return err
  return kept.length === 0 ? null : routingErrorOf(err.status, err.engine, err.source, kept)
}

/** Matches the failed segment between `fromId` and `toId`. */
const isSegment = (fromId: string, toId: string) => (seg: FailedRouteSegment) =>
  seg.fromWaypointId === fromId && seg.toWaypointId === toId

/** Matches the failed segments that involve waypoint `wpId`. */
const involvesWaypoint = (wpId: string) => (seg: FailedRouteSegment) =>
  seg.fromWaypointId === wpId || seg.toWaypointId === wpId

/**
 * Profile-gated namespace returned by useRoutePlanner.
 *
 * - `{ status: 'loading' }` while the server default-fetch (or loadRoute async
 *   profile fetch) is still in-flight.
 * - `{ status: 'ready', ... }` once profileConfig is populated.
 *
 * TypeScript narrows automatically via the discriminant `status`, so consumers
 * can't accidentally access `.config` / `.setConfig` / `.recalculate` /
 * `.saveRoute` before the profile is hydrated.
 */
export type RoutePlannerProfileState =
  | { status: 'loading' }
  | {
      status: 'ready'
      config: ProfileConfig
      /** Convenience: `config.profile` string (e.g. "hiking") */
      name: string
      setConfig: (cfg: ProfileConfig) => void
      setAndRecalculate: (cfg: ProfileConfig) => Promise<void>
      recalculate: () => Promise<void>
      saveRoute: (overrides?: Partial<PlannedRoute>) => void
      saveRouteAsync: (overrides: Partial<PlannedRoute>) => Promise<PlannedRoute>
      isSaving: boolean
      saveError: Error | null
    }

// ─── Internal state ───────────────────────────────────────────────────────────

interface RoutePlannerState {
  waypoints: RouteWaypoint[]
  segments: RouteSegment[]
  profileConfig: ProfileConfig | null
  sportType: string
  subType: string | null
  isElectric: boolean
  isIndoor: boolean
  isVirtual: boolean
  isCommute: boolean
  isCalculating: boolean
  calculationError: RouteCalculationError | null
  editingRouteId: string | null
  editingRouteVersion: number | null
  routingEngine: RoutingEngine
  brouterProfile: string
  // V6 retrofit: aggregated stats shape across all segments. null means no stats
  // are available (BRouter engine, or no segments).
  routeStats: RouteStats | null
  // _statsCache: per-segment cache keyed by `${from_waypoint}:${to_waypoint}`.
  // Not returned by the hook; internal only. It lives in the same state object
  // as segments[] so a state update stays atomic.
  _statsCache: Record<string, RouteStats>
  // Spec Rev 2.3 / §6.2: central profile state fed by four sources
  // (segment profiles, BRouter fallback, lazy fill, loaded route).
  effectiveProfile: RouteElevationPoint[] | null
  routeSchemaVersion: number | null
  // Lazy fill (Phase 5) is prepared here already (Spec §R7).
  lazyFillInProgress: boolean
  // Monotonically increasing counter for stale checks across concurrent loadRoute calls.
  lazyFillToken: number
  lazyFillPendingSave: boolean
  // Per-segment fill tokens for offroad DEM fetches (Phase D.2).
  // Key = `from_waypoint:to_waypoint`, value = monotonically increasing counter.
  // Allocated from _fillTokenCountersRef and mirrored here for the race-guard.
  fillTokens: Map<string, number>
  // Bug B (2026-04-24): Engine-switch must not recompute when a saved route
  // was loaded and the target engine has no pending profile/setting change.
  // - lastRenderedEngine: engine whose computation produced the current
  //   `segments`. null = not rendered yet (fresh hook, pre-load).
  // - dirtyEngines: per-engine flag set when its profile/settings changed
  //   since the last render. Cleared when that engine renders.
  lastRenderedEngine: RoutingEngine | null
  dirtyEngines: { badrouter: boolean; brouter: boolean }
}

const INITIAL_STATE: RoutePlannerState = {
  waypoints: [],
  segments: [],
  profileConfig: null,
  sportType: 'hiking',
  subType: null,
  isElectric: false,
  isIndoor: false,
  isVirtual: false,
  isCommute: false,
  isCalculating: false,
  calculationError: null,
  editingRouteId: null,
  editingRouteVersion: null,
  routingEngine: 'badrouter',
  brouterProfile: 'hiking-mountain',
  routeStats: null,
  _statsCache: {},
  effectiveProfile: null,
  routeSchemaVersion: null,
  lazyFillInProgress: false,
  lazyFillToken: 0,
  lazyFillPendingSave: false,
  fillTokens: new Map(),
  lastRenderedEngine: null,
  dirtyEngines: { badrouter: false, brouter: false },
}

// ─── Helpers ──────────────────────────────────────────────────────────────────

/**
 * State without the segment between `fromId` and `toId`, with its cached
 * stats. The aggregate stats follow the remaining segments when all of them
 * are cached; otherwise they are dropped, since their ranges point into the
 * line of the removed segment.
 */
function withoutSegment(s: RoutePlannerState, fromId: string, toId: string): RoutePlannerState {
  const segments = s.segments.filter(seg => !(seg.from_waypoint === fromId && seg.to_waypoint === toId))
  if (segments.length === s.segments.length) return s
  const _statsCache = { ...s._statsCache }
  delete _statsCache[`${fromId}:${toId}`]
  const allCached = segments.every(seg => _statsCache[`${seg.from_waypoint}:${seg.to_waypoint}`])
  return {
    ...s,
    segments,
    _statsCache,
    routeStats: allCached ? mergeSegmentStatsForState(segments, _statsCache) : null,
  }
}

// localStorage key for the last selected routing profile. Read on mount to
// hydrate defaults, written whenever the user switches profiles. Convention
// matches `skadia-map-viewport` / `skadia-map-defaults` (see lib/mapStyles.ts,
// pages/MapPage.tsx).
const ROUTING_PROFILE_STORAGE_KEY = 'skadia-routing-profile'
const DEFAULT_ROUTING_PROFILE = 'hiking'
const LEGACY_PROFILE_DEFAULT_ALIASES: Record<string, string> = {
  outdoor: DEFAULT_ROUTING_PROFILE,
}

function profileDefaultsName(profile: string | null | undefined): string {
  if (!profile) return DEFAULT_ROUTING_PROFILE
  return LEGACY_PROFILE_DEFAULT_ALIASES[profile] ?? profile
}

function profileDefaultsNameForRoute(route: Pick<PlannedRoute, 'profile' | 'sport_type' | 'sub_type'>): string {
  const storedProfile = route.profile?.trim()
  if (storedProfile && storedProfile !== 'outdoor') return profileDefaultsName(storedProfile)

  const tuple = normalizeSportTuple(route.sport_type ?? '', route.sub_type ?? null)
  if (tuple.sportType === 'cycling') {
    if (tuple.subType === 'mountain' || tuple.subType === 'mountain_biking') return 'mtb'
    if (tuple.subType === 'gravel_cycling') return 'gravel'
    if (tuple.subType === 'road' || tuple.subType === 'road_cycling') return 'road'
    return 'trekking'
  }
  return DEFAULT_ROUTING_PROFILE
}

function readStoredProfile(): string {
  try {
    const stored = localStorage.getItem(ROUTING_PROFILE_STORAGE_KEY)
    if (stored && stored.length > 0) return profileDefaultsName(stored)
  } catch {
    // localStorage unavailable (SSR / private mode / quota) — fall through.
  }
  return DEFAULT_ROUTING_PROFILE
}

function writeStoredProfile(name: string): void {
  try {
    localStorage.setItem(ROUTING_PROFILE_STORAGE_KEY, name)
  } catch {
    // Ignore — persistence is a UX polish, not critical.
  }
}

function clearStoredProfile(): void {
  try {
    localStorage.removeItem(ROUTING_PROFILE_STORAGE_KEY)
  } catch {
    // Ignore.
  }
}

function assignWaypointTypes(waypoints: RouteWaypoint[]): RouteWaypoint[] {
  if (waypoints.length === 0) return waypoints
  return waypoints.map((w, i) => ({
    ...w,
    type: i === 0 ? 'start' : i === waypoints.length - 1 ? 'end' : 'via',
  }))
}

function buildSegmentFromFeature(
  from: RouteWaypoint,
  to: RouteWaypoint,
  feature: GeoJSON.Feature | undefined,
  isFallback: boolean,
): RouteSegment {
  const props = feature?.properties ?? {}
  // BadRouter uses distance_m/ascent_m/descent_m, BRouter uses track-length/filtered ascend/descend
  const distance = Number(props['distance_m'] ?? props['track-length']) || 0
  // total_distance_m is approach-inclusive (set by BadRouter addApproach); absent on BRouter/offroad.
  const totalDistanceM = props['total_distance_m'] != null ? Number(props['total_distance_m']) : undefined
  const gain = Number(props['ascent_m'] ?? props['filtered ascend']) || 0
  const loss = Number(props['descent_m'] ?? props['filtered descend']) || 0

  const geometry = feature?.geometry as GeoJSON.LineString | undefined
  const approachFrom = props['approach_from'] as number[][] | undefined
  const approachTo = props['approach_to'] as number[][] | undefined
  const subSegments = (props['segments'] as RouteSubSegment[] | undefined) ?? []

  // Backend (services/api/internal/routing/result.go:188-197) emits
  // properties.elevation_profile as Array<{dist_m, ele_m}> per Feature.
  // Without extracting it here, buildCombinedProfileFromSegments returns null
  // and the BRouter-fallback fires even for BadRouter routes (Critic #2).
  const rawProfile = props['elevation_profile']
  let elevationProfile: RouteElevationPoint[] | undefined
  if (Array.isArray(rawProfile) && rawProfile.length > 0) {
    const filtered = rawProfile
      .filter(
        // ele_m may be null (DEM coverage gap — Spec §6 Class A). Pass null through
        // so the chart can render an honest gap rather than interpolating fake heights.
        (pt): pt is { dist_m: number; ele_m: number | null } =>
          pt != null &&
          typeof pt === 'object' &&
          typeof (pt as { dist_m?: unknown }).dist_m === 'number' &&
          ((pt as { ele_m?: unknown }).ele_m === null || typeof (pt as { ele_m?: unknown }).ele_m === 'number'),
      )
      .map(pt => ({ dist_m: pt.dist_m, ele_m: pt.ele_m }))
    if (filtered.length > 0) elevationProfile = filtered
  }

  return {
    from_waypoint: from.id,
    to_waypoint: to.id,
    mode: isFallback ? 'offroad' : 'routed',
    geometry,
    control_points: isFallback ? [from.latlng, to.latlng] : [],
    smooth: true,
    distance_m: distance,
    total_distance_m: totalDistanceM,
    elevation_gain: gain,
    elevation_loss: loss,
    approach_from: approachFrom,
    approach_to: approachTo,
    sub_segments: subSegments,
    elevation_profile: elevationProfile,
  }
}

/** Rebuild geometry for an offroad segment from its control points. */
function rebuildOffroadGeometry(seg: RouteSegment): RouteSegment {
  const cps = seg.control_points ?? []
  const lineCoords = seg.smooth ? catmullRom(cps) : [...cps]
  // Convert to GeoJSON [lng, lat] for geometry
  const geoCoords = lineCoords.map(([lat, lng]) => [lng, lat] as [number, number])
  return {
    ...seg,
    geometry: geoCoords.length >= 2 ? { type: 'LineString', coordinates: geoCoords } : undefined,
    distance_m: polylineDistanceM(lineCoords),
    elevation_estimated: true,
  }
}

// ─── RouteStats types + helpers ───────────────────────────────────────────────

// Central stats shape. It is filled from /routing/route-internal (source 1),
// loadSuggestion (source 2), and recalculateAll (source 3), then set to null on
// segment reset (source 4: recalculateAll, clear, setRoutingEngine, loadWaypoints).
// Keys match RouteSuggestion enrichment exactly (Spec §4.2.4 E).
//
// CoordRange shape: {from: number, to: number} (to exclusive), verified in
// api/routes.ts:375-378. PassedSummit has no coord_index field; position is via
// lat/lng, verified in api/routes.ts:380-388.
export type RouteStats = {
  forest_pct: number | null
  protected_pct: number | null
  forest_ranges: CoordRange[] | null
  protected_ranges: CoordRange[] | null
  sac_ranges: Record<string, CoordRange[]> | null
  mtb_ranges: Record<string, CoordRange[]> | null
  vf_ranges: Record<string, CoordRange[]> | null
  vf_unknown_ranges: CoordRange[] | null
  summits_passed: PassedSummit[] | null
  // coordinates: reference coordinate array used to resolve all range indexes.
  // In the multi-segment case, concatenate all segment coordinates and dedupe
  // the first coordinate of each following segment (Spec §4.2.4 E).
  coordinates: number[][]
}

function extractRouteStatsFromFeature(feature: GeoJSON.Feature | undefined): RouteStats | null {
  const props = feature?.properties
  if (!props) return null
  const hasAnyKey =
    'forest_pct' in props ||
    'protected_pct' in props ||
    'sac_ranges' in props ||
    'mtb_ranges' in props ||
    'vf_ranges' in props ||
    'vf_unknown_ranges' in props ||
    'summits_passed' in props ||
    'forest_ranges' in props ||
    'protected_ranges' in props
  if (!hasAnyKey) return null
  const coords = ((feature?.geometry as GeoJSON.LineString | undefined)?.coordinates ?? []) as number[][]
  return {
    forest_pct: (props.forest_pct as number) ?? null,
    protected_pct: (props.protected_pct as number) ?? null,
    forest_ranges: (props.forest_ranges as RouteStats['forest_ranges']) ?? null,
    protected_ranges: (props.protected_ranges as RouteStats['protected_ranges']) ?? null,
    sac_ranges: (props.sac_ranges as RouteStats['sac_ranges']) ?? null,
    mtb_ranges: (props.mtb_ranges as RouteStats['mtb_ranges']) ?? null,
    vf_ranges: (props.vf_ranges as RouteStats['vf_ranges']) ?? null,
    vf_unknown_ranges: (props.vf_unknown_ranges as RouteStats['vf_unknown_ranges']) ?? null,
    summits_passed: (props.summits_passed as RouteStats['summits_passed']) ?? null,
    coordinates: coords,
  }
}

/**
 * Build combined elevation profile from per-segment RouteElevationPoint[] arrays.
 *
 * Distance convention (Spec §10 Q1 + §6.2):
 * - segment.elevation_profile[i].dist_m is segment-local and starts at 0 per segment.
 * - The helper adds the profile's final dist_m, NOT seg.distance_m, because
 *   seg.distance_m would be approach-inclusive and drift from the approach-exclusive profile
 *   Spec §5.5).
 *
 * Axis mismatch (regression case): when a segment has no profile, seg.distance_m
 * is used as the fallback offset. For routed segments that is approach-inclusive;
 * for offroad it is approach-exclusive. The resulting drift is typically 10-100 m
 * depending on approach length, roughly one elevation-profile sample interval.
 * Accepted drift in Phase 1.
 *
 * Phase 4 follow-up (Plan §10 Q1, hover sync): fix this via a per-segment
 * profile_dist_m field that provides the actual routed distance excluding the approach.
 * Quantitative coverage belongs in TestBuildCombinedProfileFromSegments_NoProfile_DistanceDrift.
 *
 * Junction dedupe: skip the first profile sample of each following segment
 * because it duplicates the previous segment's last point.
 *
 * Exported for unit tests only.
 */
// Perf (Wave 3, Fix 4): cost analysis: O(W) map build + O(S log S) sort +
// O(N) double loop across segments x profile points. One push and one object per
// profile point, with no allocations in the inner loop. Measured at about <2ms
// for 100km / 10 segments / 5000 profile points, so no architecture change is useful.
export function buildCombinedProfileFromSegments(
  segments: RouteSegment[],
  waypoints: RouteWaypoint[],
): RouteElevationPoint[] | null {
  // Defensive sort: segments may be temporarily out of waypoint order during
  // recalculation (mirrors combinedCoordinates logic).
  const wpOrder = new Map(waypoints.map((wp, i) => [wp.id, i]))
  const sorted = [...segments].sort(
    (a, b) => (wpOrder.get(a.from_waypoint) ?? Infinity) - (wpOrder.get(b.from_waypoint) ?? Infinity),
  )
  const out: RouteElevationPoint[] = []
  let distAccum = 0
  let hadAny = false
  for (const seg of sorted) {
    const p = seg.elevation_profile
    if (!p || p.length === 0) {
      // No profile: still advance distAccum by segment distance for axis continuity.
      distAccum += seg.distance_m ?? 0
      continue
    }
    const startIdx = hadAny ? 1 : 0
    for (let i = startIdx; i < p.length; i++) {
      out.push({ dist_m: distAccum + p[i].dist_m, ele_m: p[i].ele_m })
    }
    // Advance by the profile's last dist_m (approach-exclusive, Spec §5.5).
    distAccum += p[p.length - 1].dist_m
    hadAny = true
  }
  return out.length > 0 ? out : null
}

/** Exported for unit tests only — do not use in production code outside this file. */
export function mergeSegmentStatsForState(
  segments: RouteSegment[],
  cache: Record<string, RouteStats>,
): RouteStats | null {
  if (segments.length === 0) return null

  // Early-out: no segment has a cache entry, so this is a full BRouter route.
  const anyStats = segments.some(s => cache[`${s.from_waypoint}:${s.to_waypoint}`])
  if (!anyStats) return null

  // Distance-weighted percentage values (forest_pct, protected_pct).
  let totalDist = 0
  let forestWeighted = 0
  let protectedWeighted = 0

  // Range maps with coordinate-offset shifts per segment.
  const sacMerged: Record<string, CoordRange[]> = {}
  const mtbMerged: Record<string, CoordRange[]> = {}
  const vfMerged: Record<string, CoordRange[]> = {}
  const vfUnknownMerged: CoordRange[] = []
  const forestRangesMerged: CoordRange[] = []
  const protectedRangesMerged: CoordRange[] = []
  const summitsMerged: PassedSummit[] = []
  const coordinatesMerged: number[][] = []

  /** Shift flat CoordRange[] by coordOffset and push into dst. */
  const shiftFlatRanges = (src: CoordRange[] | null, dst: CoordRange[]) => {
    if (!src) return
    for (const r of src) {
      dst.push({ from: r.from + coordOffset, to: r.to + coordOffset })
    }
  }

  let coordOffset = 0
  for (let i = 0; i < segments.length; i++) {
    const seg = segments[i]
    const stats = cache[`${seg.from_waypoint}:${seg.to_waypoint}`]
    const segCoords = (seg.geometry?.coordinates ?? []) as number[][]
    const segLen = segCoords.length

    // Merge coordinates with dedupe: skip the first coordinate from segment 2 onward.
    if (i === 0) {
      for (const c of segCoords) coordinatesMerged.push(c)
    } else {
      for (let j = 1; j < segLen; j++) coordinatesMerged.push(segCoords[j])
    }

    // regression case fix: always add seg.distance_m to totalDist so that segments
    // without stats (e.g. BRouter-fallover leg) count as 0 % rather than being
    // excluded from the denominator. This keeps forest_pct / protected_pct
    // proportional to the full route distance, not just the BadRouter portion.
    totalDist += seg.distance_m
    if (stats) {
      if (stats.forest_pct != null) forestWeighted += stats.forest_pct * seg.distance_m
      if (stats.protected_pct != null) protectedWeighted += stats.protected_pct * seg.distance_m

      const shiftRangesInto = (src: Record<string, CoordRange[]> | null, dst: Record<string, CoordRange[]>) => {
        if (!src) return
        for (const [key, ranges] of Object.entries(src)) {
          if (!dst[key]) dst[key] = []
          for (const r of ranges) {
            dst[key].push({ from: r.from + coordOffset, to: r.to + coordOffset })
          }
        }
      }
      shiftRangesInto(stats.sac_ranges, sacMerged)
      shiftRangesInto(stats.mtb_ranges, mtbMerged)
      shiftRangesInto(stats.vf_ranges, vfMerged)
      if (stats.vf_unknown_ranges) {
        for (const r of stats.vf_unknown_ranges) {
          vfUnknownMerged.push({ from: r.from + coordOffset, to: r.to + coordOffset })
        }
      }
      shiftFlatRanges(stats.forest_ranges, forestRangesMerged)
      shiftFlatRanges(stats.protected_ranges, protectedRangesMerged)
      if (stats.summits_passed) {
        // Dedupe summits that can appear twice at segment boundaries.
        // regression case fix: osm_id=0 (DB import bug) uses coordinate fallback key instead of osm_id,
        // otherwise all osm_id=0 summits are incorrectly treated as duplicates. Real summits are keyed
        // by OSM type + id: a node and a way can share the same id number.
        const dedupKey = (sm: { osm_id: number; osm_type?: string; lat: number; lng: number }) =>
          sm.osm_id > 0 ? `${sm.osm_type ?? ''}${sm.osm_id}` : `${sm.lat.toFixed(5)},${sm.lng.toFixed(5)}`
        const seenKeys = new Set(summitsMerged.map(dedupKey))
        for (const sm of stats.summits_passed) {
          const key = dedupKey(sm)
          if (!seenKeys.has(key)) {
            seenKeys.add(key)
            summitsMerged.push(sm)
          }
        }
      }
    }

    // Advance the coordinate offset. For i==0, it grows by segLen.
    // For i>0, it grows by segLen-1 because the first coordinate was skipped.
    coordOffset += i === 0 ? segLen : Math.max(segLen - 1, 0)
  }

  return {
    forest_pct: totalDist > 0 ? forestWeighted / totalDist : null,
    protected_pct: totalDist > 0 ? protectedWeighted / totalDist : null,
    forest_ranges: forestRangesMerged.length > 0 ? forestRangesMerged : null,
    protected_ranges: protectedRangesMerged.length > 0 ? protectedRangesMerged : null,
    sac_ranges: Object.keys(sacMerged).length > 0 ? sacMerged : null,
    mtb_ranges: Object.keys(mtbMerged).length > 0 ? mtbMerged : null,
    vf_ranges: Object.keys(vfMerged).length > 0 ? vfMerged : null,
    vf_unknown_ranges: vfUnknownMerged.length > 0 ? vfUnknownMerged : null,
    summits_passed: summitsMerged.length > 0 ? summitsMerged : null,
    coordinates: coordinatesMerged,
  }
}

// ─── RouteStats persistence helpers ───────────────────────────────────────────

/**
 * Serialize RouteStats into a JSON-safe object for the enrichment JSONB payload.
 * The `coordinates` field is NOT persisted (it is a runtime index into the
 * combined segment geometry and is rebuilt on load).
 */
function serializeRouteStats(stats: RouteStats): Record<string, unknown> {
  return {
    forest_pct: stats.forest_pct,
    protected_pct: stats.protected_pct,
    forest_ranges: stats.forest_ranges,
    protected_ranges: stats.protected_ranges,
    sac_ranges: stats.sac_ranges,
    mtb_ranges: stats.mtb_ranges,
    vf_ranges: stats.vf_ranges,
    vf_unknown_ranges: stats.vf_unknown_ranges,
    summits_passed: stats.summits_passed,
  }
}

/**
 * Deserialize a stored enrichment JSONB payload back into RouteStats.
 * Returns null if the payload is absent or has an unrecognised version.
 * `coordinates` is set to [] — it is rebuilt from segment geometries at runtime.
 *
 * Used in T5.4 (loadRoute hydration).
 */
export function deserializeRouteStats(enrichment: Record<string, unknown> | null | undefined): RouteStats | null {
  if (!enrichment || enrichment.enrichment_version !== 1) return null
  return {
    forest_pct: enrichment.forest_pct as number | null,
    protected_pct: enrichment.protected_pct as number | null,
    forest_ranges: enrichment.forest_ranges as RouteStats['forest_ranges'],
    protected_ranges: enrichment.protected_ranges as RouteStats['protected_ranges'],
    sac_ranges: enrichment.sac_ranges as RouteStats['sac_ranges'],
    mtb_ranges: enrichment.mtb_ranges as RouteStats['mtb_ranges'],
    vf_ranges: enrichment.vf_ranges as RouteStats['vf_ranges'],
    vf_unknown_ranges: enrichment.vf_unknown_ranges as RouteStats['vf_unknown_ranges'],
    summits_passed: enrichment.summits_passed as RouteStats['summits_passed'],
    coordinates: [],
  }
}

/** Distance and climb of a route, summed over its segments. */
function segmentTotals(segments: RouteSegment[]): {
  distance_m: number
  elevation_gain: number
  elevation_loss: number
} {
  return {
    // Use approach-inclusive total_distance_m when available (BadRouter); fall back to
    // network-only distance_m for BRouter and offroad segments (Spec §5.5 / regression case).
    distance_m: segments.reduce((acc, seg) => acc + (seg.total_distance_m ?? seg.distance_m), 0),
    elevation_gain: segments.reduce((acc, seg) => acc + seg.elevation_gain, 0),
    elevation_loss: segments.reduce((acc, seg) => acc + seg.elevation_loss, 0),
  }
}

function routeStatsForLoadedRoute(route: PlannedRoute): RouteStats | null {
  const baseStats = deserializeRouteStats(route.enrichment ?? null)
  if (!baseStats) return null

  const wpOrder = new Map(route.waypoints.map((wp, i) => [wp.id, i]))
  const sortedSegs = [...route.segments].sort(
    (a, b) => (wpOrder.get(a.from_waypoint) ?? Infinity) - (wpOrder.get(b.from_waypoint) ?? Infinity),
  )
  const coords: number[][] = []
  for (let i = 0; i < sortedSegs.length; i++) {
    const segCoords = (sortedSegs[i].geometry?.coordinates ?? []) as number[][]
    if (i === 0) {
      for (const c of segCoords) coords.push(c)
    } else {
      for (let j = 1; j < segCoords.length; j++) coords.push(segCoords[j])
    }
  }
  return { ...baseStats, coordinates: coords }
}

function lineStringFromRouteGeometry(route: PlannedRoute): GeoJSON.LineString | null {
  if (!route.geometry_geojson) return null

  let parsed: unknown
  try {
    parsed = JSON.parse(route.geometry_geojson)
  } catch {
    return null
  }

  const geojson = parsed as { type?: string }
  if (geojson.type === 'LineString' && Array.isArray((parsed as GeoJSON.LineString).coordinates)) {
    return parsed as GeoJSON.LineString
  }
  if (geojson.type === 'Feature') {
    const feature = parsed as GeoJSON.Feature
    return feature.geometry?.type === 'LineString' ? feature.geometry : null
  }
  if (geojson.type === 'FeatureCollection') {
    const collection = parsed as GeoJSON.FeatureCollection
    const firstLine = collection.features.find(feature => feature.geometry?.type === 'LineString')
    return firstLine?.geometry as GeoJSON.LineString | null
  }
  return null
}

function distanceForCoordinates(coords: GeoJSON.Position[]): number {
  let dist = 0
  for (let i = 1; i < coords.length; i++) {
    dist += haversineDistanceM([coords[i - 1][0], coords[i - 1][1]], [coords[i][0], coords[i][1]])
  }
  return dist
}

function routeWithGeometryFallback(route: PlannedRoute): PlannedRoute {
  if (route.waypoints.length >= 2 && route.segments.length > 0) return route

  const line = lineStringFromRouteGeometry(route)
  const coords = line?.coordinates ?? []
  if (coords.length < 2) return route

  const start = coords[0]
  const end = coords[coords.length - 1]
  const startWaypoint = route.waypoints[0] ?? {
    id: `${route.id}-legacy-start`,
    latlng: [start[1], start[0]] as [number, number],
    type: 'start' as const,
  }
  const endWaypoint = route.waypoints[route.waypoints.length - 1] ?? {
    id: `${route.id}-legacy-end`,
    latlng: [end[1], end[0]] as [number, number],
    type: 'end' as const,
  }
  const waypoints = assignWaypointTypes([startWaypoint, endWaypoint])
  const distanceM = route.total_distance_m ?? distanceForCoordinates(coords)

  return {
    ...route,
    waypoints,
    segments: [
      {
        from_waypoint: waypoints[0].id,
        to_waypoint: waypoints[1].id,
        mode: 'routed',
        geometry: { type: 'LineString', coordinates: coords },
        control_points: [],
        smooth: false,
        distance_m: distanceM,
        elevation_gain: route.total_elevation_gain ?? 0,
        elevation_loss: route.total_elevation_loss ?? 0,
        elevation_profile: route.elevation_profile ?? null,
      },
    ],
  }
}

function routeNeedsGeometryHydration(route: PlannedRoute): boolean {
  return route.segments.length === 0 && (lineStringFromRouteGeometry(route)?.coordinates.length ?? 0) >= 2
}

function sampleViaPointsFromGeometry(line: GeoJSON.LineString, maxVia = 25): [number, number][] {
  const coords = line.coordinates
  if (coords.length <= 2) return []

  const interiorStart = 1
  const interiorEnd = coords.length - 2
  const interiorCount = interiorEnd - interiorStart + 1
  const out: [number, number][] = []

  if (interiorCount <= maxVia) {
    for (let i = interiorStart; i <= interiorEnd; i++) {
      out.push([coords[i][1], coords[i][0]])
    }
    return out
  }

  const used = new Set<number>()
  for (let slot = 1; slot <= maxVia; slot++) {
    const idx = Math.round(((coords.length - 1) * slot) / (maxVia + 1))
    if (idx <= 0 || idx >= coords.length - 1 || used.has(idx)) continue
    used.add(idx)
    out.push([coords[idx][1], coords[idx][0]])
  }
  return out
}

// ─── Offroad DEM fill helper ──────────────────────────────────────────────────

/** Haversine distance in meters between two [lon, lat] points. */
function haversineDistanceM(a: [number, number], b: [number, number]): number {
  const R = 6371000
  const dLat = ((b[1] - a[1]) * Math.PI) / 180
  const dLon = ((b[0] - a[0]) * Math.PI) / 180
  const sinDLat = Math.sin(dLat / 2)
  const sinDLon = Math.sin(dLon / 2)
  const h = sinDLat * sinDLat + Math.cos((a[1] * Math.PI) / 180) * Math.cos((b[1] * Math.PI) / 180) * sinDLon * sinDLon
  return 2 * R * Math.asin(Math.sqrt(h))
}

/** Insert intermediate vertices along each polyline edge so the maximum gap
 *  between consecutive vertices is ≤ stepM. Endpoints are preserved exactly.
 *  No-op when the input has < 2 coordinates. */
function densifyLineString(line: GeoJSON.LineString, stepM: number): GeoJSON.LineString {
  const coords = line.coordinates as [number, number][]
  if (coords.length < 2 || stepM <= 0) return line

  const out: [number, number][] = [coords[0]]
  for (let i = 1; i < coords.length; i++) {
    const a = coords[i - 1]
    const b = coords[i]
    const segM = haversineDistanceM(a, b)
    if (segM > stepM) {
      const subdivisions = Math.ceil(segM / stepM)
      for (let k = 1; k < subdivisions; k++) {
        const t = k / subdivisions
        out.push([a[0] + (b[0] - a[0]) * t, a[1] + (b[1] - a[1]) * t])
      }
    }
    out.push(b)
  }
  return { type: 'LineString', coordinates: out }
}

const OFFROAD_DENSIFY_STEP_M = 25

/**
 * Pure async helper: densifies an offroad segment's polyline to ≤25m vertex
 * spacing, samples DEM elevation at every (densified) vertex, and returns the
 * segment with both the dense geometry AND elevation_profile populated. The
 * dense geometry is what the map and the hover-coord-map consume so the
 * profile↔coord 1:1 invariant holds and hover tracks the user's offroad line
 * smoothly instead of jumping between the user's 2-3 click points.
 *
 * Returns the segment unchanged when:
 * - mode !== 'offroad' (no-op for routed segments)
 * - geometry is missing (segment not yet built)
 *
 * The addToast callback is forwarded to getElevationAtVerticesChunked so the
 * DEM-coverage warning (Spec §6 Class B) fires at most once per session.
 * Pass null to suppress (e.g. tests without a toast provider).
 */
async function fillOffroadSegmentProfile(
  seg: RouteSegment,
  addToast: Parameters<typeof getElevationAtVerticesChunked>[1],
): Promise<RouteSegment> {
  if (seg.mode !== 'offroad' || !seg.geometry) return seg
  const denseGeometry = densifyLineString(seg.geometry, OFFROAD_DENSIFY_STEP_M)
  const profile = await getElevationAtVerticesChunked(denseGeometry, addToast)
  // ele_m may be null (DEM coverage gap — Phase A.0 nullable); pass through as-is.
  return { ...seg, geometry: denseGeometry, elevation_profile: profile }
}

// ─── Hook ─────────────────────────────────────────────────────────────────────

export function useRoutePlanner() {
  const { t } = useTranslation()
  const [state, setState] = useState<RoutePlannerState>(INITIAL_STATE)
  const queryClient = useQueryClient()
  const { addToast } = useToast()
  const loadedRouteRef = useRef<PlannedRoute | null>(null)

  // Bug B (2026-04-25): tracks which source produced the current
  // state.effectiveProfile ('segments' = full per-segment aggregate,
  // 'dem-fallback' = 200-sample DEM resampling, 'none' = no profile yet).
  // Used by the effectiveProfile-sync useEffect to reject regressions where
  // a shorter dem-fallback would overwrite a longer segments-based profile.
  const _prevSourceRef = useRef<'segments' | 'dem-fallback' | 'none'>('none')

  // Ref to fillOffroadAndApply so _calculateSegment (stable [] deps) can call it
  // without needing it as a dep (avoids recreating the calculate callback on
  // every addToast identity change).
  const _fillOffroadRef = useRef<((seg: RouteSegment) => Promise<void>) | null>(null)

  // Per-segment fill-token counters. Allocated synchronously (ref, not state)
  // so that token assignment never writes to outer variables inside a setState
  // updater — which React StrictMode prohibits (updaters may run twice).
  // The allocated value is then mirrored into state so the race-guard in the
  // completion updater can compare against s.fillTokens without an extra ref read.
  const _fillTokenCountersRef = useRef<Map<string, number>>(new Map())

  // The latest planner state, including every update that React has not
  // rendered yet. Every state change goes through updateState, which applies
  // the updater to this ref at once and hands the result to React. Actions read
  // the route they act on from here.
  //
  // Values must never be taken out of a React state updater: React runs an
  // updater at call time only while no other update of the component is
  // queued. Otherwise (for example in the same batch as another update) it
  // runs during the next render, and a value read from it right after the
  // call is still unset. The render state (`state`) lags behind in the same
  // way until React renders.
  const _stateRef = useRef(state)

  /** Applies `update` to the latest state at once and schedules the render. */
  const updateState = useCallback((update: (s: RoutePlannerState) => RoutePlannerState): void => {
    const prev = _stateRef.current
    const next = update(prev)
    if (next === prev) return
    _stateRef.current = next
    setState(next)
  }, [])

  // ── Scale-Pin + Hover state (SAC / MTB / Via Ferrata) ────────────────────────
  // scalePin: persistent selection (badge click, remains until another click or reset).
  // scaleHover: transient (badge hover, cleared on mouseleave).
  // scaleEffective = scalePin ?? scaleHover. A pinned badge wins; otherwise the
  // hovered badge is shown as a preview. Consumers (MapPage, ScaleLegend) read
  // scaleEffective instead of scalePin so hover can provide a map preview including
  // the legend without requiring the user to click.
  const [scalePin, setScalePin] = useState<'sac' | 'mtb' | 'vf' | null>(null)
  const [scaleHover, setScaleHover] = useState<'sac' | 'mtb' | 'vf' | null>(null)

  const togglePin = useCallback((kind: 'sac' | 'mtb' | 'vf') => {
    setScalePin(prev => (prev === kind ? null : kind))
  }, [])

  const resetScalePin = useCallback(() => {
    setScalePin(null)
    setScaleHover(null)
  }, [])

  const scaleEffective = scalePin ?? scaleHover

  // ── Capabilities ────────────────────────────────────────────────────────────

  const capabilitiesQuery = useCapabilities()
  const capabilitiesLoaded = capabilitiesQuery.data !== undefined
  const capabilitiesFailed = capabilitiesQuery.isError
  const badRouterAvailable = featureAvailable(capabilitiesQuery.data, 'badrouter')
  const capabilitiesLoadedRef = useRef(capabilitiesLoaded)
  const badRouterAvailableRef = useRef(badRouterAvailable)
  capabilitiesLoadedRef.current = capabilitiesLoaded
  badRouterAvailableRef.current = badRouterAvailable

  // Track whether full server profile defaults have been hydrated (vs. lightweight
  // BRouter fallback `{ profile }` when BadRouter is unavailable) and prevent
  // concurrent mount-hydration requests.
  const serverDefaultsHydratedRef = useRef(false)
  const usingFallbackProfileRef = useRef(false)
  const mountHydrationInFlightRef = useRef(false)

  // Set default engine based on capabilities: if BadRouter is unavailable for
  // fresh planning (or capabilities failed to load), fall back to BRouter and
  // seed a lightweight profileConfig so BRouter planning, editing, and saving
  // remain fully operational without waiting on BadRouter profile defaults.
  useEffect(() => {
    if ((!capabilitiesLoaded && !capabilitiesFailed) || badRouterAvailable) return
    const fallbackProfile = readStoredProfile()
    const s = _stateRef.current
    const nextEngine =
      s.routingEngine === 'badrouter' && s.editingRouteId === null && s.segments.length === 0
        ? ('brouter' as const)
        : s.routingEngine
    const needsFallbackConfig = s.profileConfig === null
    if (!needsFallbackConfig && nextEngine === s.routingEngine) return
    const shouldRoutePendingWaypoints =
      needsFallbackConfig && s.editingRouteId === null && s.segments.length === 0 && s.waypoints.length >= 2
    if (needsFallbackConfig) usingFallbackProfileRef.current = true
    updateState(prev => ({
      ...prev,
      routingEngine: nextEngine,
      profileConfig: needsFallbackConfig ? { profile: fallbackProfile } : prev.profileConfig,
    }))
    // Waypoints set before any profile existed are routed now that one exists.
    if (shouldRoutePendingWaypoints) void recalculateAll()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [capabilitiesLoaded, capabilitiesFailed, badRouterAvailable])

  // ── Mount-fetch: hydrate profile defaults from server (BadRouter only) ──────

  useEffect(() => {
    if (serverDefaultsHydratedRef.current || mountHydrationInFlightRef.current) return
    if (!capabilitiesLoaded || !badRouterAvailable) return
    // Never overwrite a loaded saved route or populated draft (Spec §7.4).
    if (state.editingRouteId !== null || state.segments.length > 0) return
    if (state.profileConfig !== null && !usingFallbackProfileRef.current) {
      serverDefaultsHydratedRef.current = true
      return
    }
    mountHydrationInFlightRef.current = true

    const storedProfile = readStoredProfile()

    const hydrate = (profileName: string): Promise<void> =>
      fetchProfileDefaults(profileName).then(resp => {
        cacheServerDefaults(profileName, resp)
        serverDefaultsHydratedRef.current = true
        const s = _stateRef.current
        // Race-guard: another flow (e.g. loadRoute for deeplink or loaded draft)
        // may have loaded a route between this useEffect firing and the fetch
        // resolving. Never overwrite a loaded route or real profileConfig.
        if (s.editingRouteId !== null || s.segments.length > 0) return
        if (s.profileConfig !== null && !usingFallbackProfileRef.current) return
        const fresh = getProfileDefaults(profileName)
        if (!fresh) return
        usingFallbackProfileRef.current = false
        updateState(prev => ({ ...prev, profileConfig: fresh }))
        // regression case: if waypoints were added before profileConfig was ready,
        // they have no segments yet — recalculate now that we have a profile.
        // recalculateAll reads the latest state, so it sees the new profileConfig.
        if (s.waypoints.length >= 2) void recalculateAll()
      })

    hydrate(storedProfile)
      .catch(err => {
        if (isFeatureUnavailableError(err)) throw err
        // Stored profile missing/renamed server-side — clear the stale entry
        // and retry with the hardcoded default. Only then surface a toast.
        if (storedProfile === DEFAULT_ROUTING_PROFILE) {
          throw err
        }
        clearStoredProfile()
        return hydrate(DEFAULT_ROUTING_PROFILE)
      })
      .catch(err => {
        if (isFeatureUnavailableError(err)) {
          void queryClient.invalidateQueries({ queryKey: CAPABILITIES_QUERY_KEY })
          if (_stateRef.current.profileConfig !== null) return
          usingFallbackProfileRef.current = true
          updateState(s => ({ ...s, profileConfig: { profile: storedProfile } }))
          return
        }
        addToast({
          type: 'error',
          title: t('routePlanner.hook.profileDefaultsLoadFailed'),
          message: t('routePlanner.hook.reloadPage'),
          duration: 0,
        })
      })
      .finally(() => {
        mountHydrationInFlightRef.current = false
      })
    // Re-runs when capabilities resolve or BadRouter availability changes;
    // serverDefaultsHydratedRef + mountHydrationInFlightRef prevent duplicate fetches.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [capabilitiesLoaded, badRouterAvailable])

  // ── Segment calculation ─────────────────────────────────────────────────────

  // Internal helper — wrapped in useCallback so callers (recalculateAll, etc.) get a stable reference
  // MUST be declared before addWaypoint/moveWaypoint which reference it
  const _calculateSegment = useCallback(
    async (
      from: RouteWaypoint,
      to: RouteWaypoint,
      profileConfig: ProfileConfig,
      engine: RoutingEngine = 'badrouter',
      brouterProf: string = 'hiking-mountain',
      options: SegmentCalculationOptions = {},
    ): Promise<void> => {
      if (engine === 'badrouter' && capabilitiesQuery.data && !featureAvailable(capabilitiesQuery.data, 'badrouter')) {
        const reason = featureReason(capabilitiesQuery.data, 'badrouter') ?? t('routePlanner.hook.notAvailable')
        addToast({
          type: 'error',
          title: t('routePlanner.hook.badRouterUnavailable'),
          message: t('routePlanner.hook.recalculateUnavailable', { reason }),
          duration: 5000,
        })
        updateState(s => ({ ...s, isCalculating: false, calculationError: { kind: 'unavailable' } }))
        return
      }
      // A failure of another segment stays visible while this one is computed
      // (recalculateAll computes the segments one after another); any other
      // error ends with the new calculation.
      updateState(s => ({
        ...s,
        isCalculating: true,
        calculationError:
          s.calculationError?.kind === 'routing' && s.calculationError.source === 'segment'
            ? errorWithoutSegments(s.calculationError, isSegment(from.id, to.id))
            : null,
      }))
      // Request points in request order: both routers get [from, to] here.
      const points: [number, number][] = [from.latlng, to.latlng]
      const waypointIds = [from.id, to.id]
      try {
        const result =
          engine === 'brouter'
            ? await computeRoute(points, brouterProf)
            : await computeInternalRoute(from.latlng, to.latlng, profileConfig)
        const failure = routingFailureOf(result)
        if (failure) {
          // A failed segment is not stored. An existing segment between the
          // two waypoints stays when it still ends on them (new profile or
          // router); after a waypoint moved it is removed, so no line ends at
          // the old position. A missing one stays missing.
          updateState(s => ({
            ...(options.endpointsMoved ? withoutSegment(s, from.id, to.id) : s),
            isCalculating: false,
            calculationError: withFailedSegment(
              s.calculationError,
              routingCalculationError(failure, engine, 'segment', from, to, points, i => waypointIds[i]),
            ),
          }))
          return
        }
        const feature = result.features[0]
        const isFallback = feature.properties?.fallback === true

        const segment = buildSegmentFromFeature(from, to, feature, isFallback)

        // V6 retrofit source 1: extract stats from the response. extractRouteStatsFromFeature
        // has a hasAnyKey guard and returns null when the response contains no enrichment
        // keys (current BRouter proxy, Spec §3 Non-Goal + §4.1.5b). No engine gate here;
        // the function is self-guarding. Note: the hasAnyKey check looks for hard-coded
        // snake_case keys (forest_pct, sac_ranges, etc.). If BRouter should ever emit stats,
        // extractRouteStatsFromFeature must be adapted to the concrete key schema; the
        // "robust against future backend changes" claim only holds while key names stay consistent.
        const statsForSegment = extractRouteStatsFromFeature(feature)
        const segmentKey = `${from.id}:${to.id}`

        updateState(s => {
          // Replace existing segment between these two waypoints, or append
          const idx = s.segments.findIndex(seg => seg.from_waypoint === from.id && seg.to_waypoint === to.id)
          const rawSegments =
            idx >= 0 ? s.segments.map((seg, i) => (i === idx ? segment : seg)) : [...s.segments, segment]

          // Sort by waypoint order to guard against concurrent fetch race conditions
          // (addWaypoint fires multiple _calculateSegment calls in parallel; the
          // fastest response wins the append race and can land out of order).
          const wpOrder = new Map(s.waypoints.map((wp, i) => [wp.id, i]))
          const newSegments = rawSegments
            .slice()
            .sort((a, b) => (wpOrder.get(a.from_waypoint) ?? Infinity) - (wpOrder.get(b.from_waypoint) ?? Infinity))

          // Update _statsCache atomically with segments.
          const newCache = { ...s._statsCache }
          if (statsForSegment) {
            newCache[segmentKey] = statsForSegment
          } else {
            delete newCache[segmentKey]
          }

          // Bug A fix (2026-04-25): preserve stats for loaded routes.
          // RouteSegment (api/routes.ts:19-34) does NOT persist per-segment stats;
          // the aggregated routeStats comes from route.enrichment JSONB.
          // If the user moves/adds a waypoint after loadRoute, _statsCache contains
          // only the newly calculated entry and the other segments are absent from
          // the cache. mergeSegmentStatsForState would then return only the new
          // segment's stats, making other segments' summit/forest/SAC stats disappear
          // from the side panel.
          //
          // Guard rule: if (a) deserialized baseStats exist (s.routeStats != null)
          // AND (b) the cache does NOT have entries for all segments, keep the old
          // routeStats. Best-effort favors a slightly stale aggregate over completely
          // lost enrichment. Once the user triggers recalculateAll() or all segments
          // are individually recalculated, the cache is complete and the merge takes over again.
          const allSegmentsInCache = newSegments.every(seg => newCache[`${seg.from_waypoint}:${seg.to_waypoint}`])
          const mergedStats = mergeSegmentStatsForState(newSegments, newCache)
          const nextRouteStats = allSegmentsInCache || s.routeStats === null ? mergedStats : s.routeStats

          return {
            ...s,
            segments: newSegments,
            _statsCache: newCache,
            routeStats: nextRouteStats,
            isCalculating: false,
            calculationError: errorWithoutSegments(s.calculationError, isSegment(from.id, to.id)),
            // Bug B: rendered geometry now reflects this engine — mark it as
            // the rendered engine and clear its dirty-flag.
            lastRenderedEngine: engine,
            dirtyEngines: { ...s.dirtyEngines, [engine]: false },
          }
        })

        // Phase D.2 — Trigger 1: kick off DEM fill for fallback (offroad) segments.
        // The segment geometry was just stored in state; fill runs concurrently.
        if (isFallback && segment.geometry) {
          void Promise.resolve().then(() => {
            _fillOffroadRef.current?.(segment)
          })
        }
      } catch {
        // Transport or HTTP failure: the panel shows a general routing error.
        updateState(s => ({
          ...(options.endpointsMoved ? withoutSegment(s, from.id, to.id) : s),
          isCalculating: false,
          calculationError: withFailedSegment(
            s.calculationError,
            routingCalculationError(
              { status: 'error', pointIndices: [] },
              engine,
              'segment',
              from,
              to,
              points,
              i => waypointIds[i],
            ),
          ),
        }))
      }
      // updateState is stable
    },
    [capabilitiesQuery.data, addToast],
  )

  // ── Offroad DEM fill (Phase D.2) ─────────────────────────────────────────────
  //
  // Per-segment token counter: fillTokens Map<segKey, counter> prevents stale
  // in-flight results from landing when the same segment was re-edited.
  //
  // Token allocation is done via _fillTokenCountersRef (synchronous, outside
  // setState) so that no side-effect writes to an outer variable inside a pure
  // setState updater. The allocated value is then mirrored into state so that
  // the race-guard in the completion updater can read s.fillTokens normally.

  const fillOffroadAndApply = useCallback(
    async (seg: RouteSegment) => {
      const segKey = `${seg.from_waypoint}:${seg.to_waypoint}`

      // Allocate token from the ref — synchronous, StrictMode-safe.
      const allocatedToken = (_fillTokenCountersRef.current.get(segKey) ?? 0) + 1
      _fillTokenCountersRef.current.set(segKey, allocatedToken)

      // Mirror into state so the completion updater can use s.fillTokens for the
      // race-guard check (pure updater — no outer-variable writes).
      updateState(s => {
        const fillTokens = new Map(s.fillTokens)
        fillTokens.set(segKey, allocatedToken)
        return { ...s, fillTokens }
      })

      const filled = await fillOffroadSegmentProfile(seg, addToast)

      updateState(s => {
        // Race-Guard: discard if a newer fill for the same segment was started.
        if (s.fillTokens.get(segKey) !== allocatedToken) return s
        // Segment-Identity-Check: segment may have been replaced (e.g. user removed
        // and re-added a waypoint while the fetch was in-flight).
        const idx = s.segments.findIndex(
          x => x.from_waypoint === seg.from_waypoint && x.to_waypoint === seg.to_waypoint,
        )
        if (idx === -1) return s
        const segments = [...s.segments]
        segments[idx] = filled
        return { ...s, segments }
      })
    },
    [addToast],
  )

  // Keep the ref in sync so _calculateSegment can call it without a dep.
  _fillOffroadRef.current = fillOffroadAndApply

  // ── Waypoint management ─────────────────────────────────────────────────────

  const addWaypoint = useCallback(
    async (latlng: [number, number], poi?: { id: number; name: string; type: string }) => {
      const newWp: RouteWaypoint = {
        id: crypto.randomUUID(),
        latlng,
        type: 'end', // will be reassigned below
        poi_id: poi?.id,
        poi_name: poi?.name,
        poi_type: poi?.type,
      }

      const s = _stateRef.current
      const updated = assignWaypointTypes([...s.waypoints, newWp])
      updateState(prev => ({ ...prev, waypoints: updated }))
      if (updated.length >= 2 && s.profileConfig) {
        void _calculateSegment(updated[updated.length - 2], newWp, s.profileConfig, s.routingEngine, s.brouterProfile)
      }
    },
    [_calculateSegment],
  )

  const removeWaypoint = useCallback((wpId: string) => {
    updateState(s => {
      const newWaypoints = assignWaypointTypes(s.waypoints.filter(w => w.id !== wpId))
      // Remove segments that involved this waypoint
      const newSegments = s.segments.filter(seg => seg.from_waypoint !== wpId && seg.to_waypoint !== wpId)
      // V6 retrofit source 4: invalidate cached stats after waypoint removal.
      // Next recalculate() will repopulate via source 1.
      return {
        ...s,
        waypoints: newWaypoints,
        segments: newSegments,
        routeStats: null,
        _statsCache: {},
        // A failure of a segment that no longer exists is no longer shown.
        calculationError: errorWithoutSegments(s.calculationError, involvesWaypoint(wpId)),
      }
    })
    // Note: adjacent segment recalculation is triggered by the caller component
    // when it calls recalculateSegmentsAfterRemoval() below.
  }, [])

  const moveWaypoint = useCallback(
    async (wpId: string, newLatlng: [number, number]) => {
      const s = _stateRef.current
      const newWaypoints = s.waypoints.map(w => (w.id === wpId ? { ...w, latlng: newLatlng } : w))
      updateState(prev => ({ ...prev, waypoints: newWaypoints }))
      const idx = newWaypoints.findIndex(w => w.id === wpId)
      const config = s.profileConfig
      if (idx === -1 || !config) return
      const pairs: Array<[RouteWaypoint, RouteWaypoint]> = []
      if (idx > 0) pairs.push([newWaypoints[idx - 1], newWaypoints[idx]])
      if (idx < newWaypoints.length - 1) pairs.push([newWaypoints[idx], newWaypoints[idx + 1]])
      // The neighbouring segments are computed one after another; the move
      // itself returns at once.
      void (async () => {
        for (const [from, to] of pairs) {
          await _calculateSegment(from, to, config, s.routingEngine, s.brouterProfile, { endpointsMoved: true })
        }
      })()
    },
    [_calculateSegment],
  )

  const reorderWaypoints = useCallback((newOrder: RouteWaypoint[]) => {
    updateState(s => {
      const retyped = assignWaypointTypes(newOrder)
      // V6 retrofit source 4: segments and stats are invalid after reorder; full recalc needed.
      // The segments change, so a routing failure of the old order is stale.
      return {
        ...s,
        waypoints: retyped,
        segments: [],
        routeStats: null,
        _statsCache: {},
        calculationError: s.calculationError?.kind === 'routing' ? null : s.calculationError,
      }
    })
  }, [])

  /** Insert a via waypoint after `afterId`, removing only the affected segment. */
  const insertViaWaypoint = useCallback((afterId: string, newWp: RouteWaypoint) => {
    updateState(s => {
      const idx = s.waypoints.findIndex(w => w.id === afterId)
      if (idx < 0 || idx >= s.waypoints.length - 1) return s
      const nextWp = s.waypoints[idx + 1]
      const newWaypoints = assignWaypointTypes([...s.waypoints.slice(0, idx + 1), newWp, ...s.waypoints.slice(idx + 1)])
      // Remove only the segment between afterId and nextWp (it will be replaced by two new ones)
      const newSegments = s.segments.filter(seg => !(seg.from_waypoint === afterId && seg.to_waypoint === nextWp.id))
      // V6 retrofit source 4: evict stats cache. The affected segment is gone;
      // two new segments will be calculated and will repopulate via source 1.
      const newCache = { ...s._statsCache }
      delete newCache[`${afterId}:${nextWp.id}`]
      return {
        ...s,
        waypoints: newWaypoints,
        segments: newSegments,
        routeStats: null,
        _statsCache: newCache,
        calculationError: errorWithoutSegments(s.calculationError, isSegment(afterId, nextWp.id)),
      }
    })
  }, [])

  const calculateSegment = useCallback(
    (from: RouteWaypoint, to: RouteWaypoint) => {
      const s = _stateRef.current
      if (!s.profileConfig) return Promise.resolve()
      return _calculateSegment(from, to, s.profileConfig, s.routingEngine, s.brouterProfile)
    },
    [_calculateSegment],
  )

  const recalculateAll = useCallback(async () => {
    resetScalePin()
    const { waypoints, profileConfig, routingEngine, brouterProfile } = _stateRef.current
    updateState(s => {
      // regression case fix (Option b): do NOT clear existing segments here.
      // Keeps DB-loaded segments visible while re-routing is in-flight, preventing
      // the visible flash (route → blank → route). _calculateSegment replaces each
      // segment in-place via findIndex+map (source 1 path).
      // Stats cache IS cleared: will be repopulated per-segment by _calculateSegment.
      // Bug #4 fix: mark the active engine dirty BEFORE kicking off the recompute,
      // so the invariant "dirty=true iff this engine has uncomputed pending changes"
      // holds during the entire in-flight window. _calculateSegment clears it on completion.
      return {
        ...s,
        isCalculating: true,
        calculationError: null,
        routeStats: null,
        _statsCache: {},
        dirtyEngines: { ...s.dirtyEngines, [s.routingEngine]: true },
      }
    })
    if (!profileConfig) {
      updateState(s => ({ ...s, isCalculating: false }))
      return
    }
    for (let i = 0; i < waypoints.length - 1; i++) {
      await _calculateSegment(waypoints[i], waypoints[i + 1], profileConfig, routingEngine, brouterProfile)
    }
    updateState(s => ({ ...s, isCalculating: false }))
  }, [_calculateSegment])

  // ── Offroad toggle ──────────────────────────────────────────────────────────

  const toggleOffroad = useCallback(
    (key: SegmentKey) => {
      const s = _stateRef.current
      const idx = s.segments.findIndex(seg => seg.from_waypoint === key.from && seg.to_waypoint === key.to)
      if (idx < 0) return
      const seg = { ...s.segments[idx] }
      const fromWp = s.waypoints.find(w => w.id === seg.from_waypoint)
      const toWp = s.waypoints.find(w => w.id === seg.to_waypoint)
      let toggled: RouteSegment
      if (seg.mode === 'routed') {
        seg.mode = 'offroad'
        seg.control_points = fromWp && toWp ? [fromWp.latlng, toWp.latlng] : seg.control_points
        seg.geometry = undefined
        toggled = rebuildOffroadGeometry(seg)
      } else {
        seg.mode = 'routed'
        seg.control_points = []
        toggled = seg
      }
      updateState(prev => ({
        ...prev,
        segments: prev.segments.map((x, i) => (i === idx ? toggled : x)),
      }))

      // A segment that is routed again is computed by the router.
      if (toggled.mode === 'routed' && fromWp && toWp && s.profileConfig) {
        void _calculateSegment(fromWp, toWp, s.profileConfig, s.routingEngine, s.brouterProfile)
      }
    },
    [_calculateSegment],
  )

  /**
   * Draws the segment between two neighbouring waypoints offroad (a straight
   * line between them), also when routing it failed and no segment exists.
   * Clears the routing failure of that segment.
   */
  const makeSegmentOffroad = useCallback((key: SegmentKey) => {
    const s = _stateRef.current
    const fromIdx = s.waypoints.findIndex(w => w.id === key.from)
    const toWp = s.waypoints[fromIdx + 1]
    if (fromIdx < 0 || !toWp || toWp.id !== key.to) return
    const fromWp = s.waypoints[fromIdx]
    const existing = s.segments.find(seg => seg.from_waypoint === key.from && seg.to_waypoint === key.to)
    const offroad = rebuildOffroadGeometry({
      ...(existing ?? {
        from_waypoint: key.from,
        to_waypoint: key.to,
        smooth: true,
        distance_m: 0,
        elevation_gain: 0,
        elevation_loss: 0,
      }),
      mode: 'offroad',
      control_points: [fromWp.latlng, toWp.latlng],
      geometry: undefined,
      sub_segments: [],
      elevation_profile: undefined,
    })
    updateState(prev => {
      const wpOrder = new Map(prev.waypoints.map((wp, i) => [wp.id, i]))
      if (wpOrder.get(key.to) !== (wpOrder.get(key.from) ?? -2) + 1) return prev
      const segments = [
        ...prev.segments.filter(seg => !(seg.from_waypoint === key.from && seg.to_waypoint === key.to)),
        offroad,
      ].sort((a, b) => (wpOrder.get(a.from_waypoint) ?? Infinity) - (wpOrder.get(b.from_waypoint) ?? Infinity))
      return {
        ...prev,
        segments,
        calculationError: errorWithoutSegments(prev.calculationError, isSegment(key.from, key.to)),
      }
    })
    // Phase D.2: the new offroad line gets its elevation from the DEM.
    void Promise.resolve().then(() => {
      _fillOffroadRef.current?.(offroad)
    })
  }, [])

  // ── Control point CRUD ──────────────────────────────────────────────────────

  const updateControlPoint = useCallback((key: SegmentKey, cpIndex: number, latlng: [number, number]) => {
    const s = _stateRef.current
    const idx = s.segments.findIndex(seg => seg.from_waypoint === key.from && seg.to_waypoint === key.to)
    if (idx < 0) return
    const seg = { ...s.segments[idx] }
    const cps = [...(seg.control_points ?? [])]
    if (cpIndex < 0 || cpIndex >= cps.length) return
    cps[cpIndex] = latlng
    seg.control_points = cps
    const updatedSeg = rebuildOffroadGeometry(seg)
    updateState(prev => {
      // Re-validate inside updater: the segment must still exist at the same position.
      const i = prev.segments.findIndex(sg => sg.from_waypoint === key.from && sg.to_waypoint === key.to)
      if (i < 0) return prev
      const segments = [...prev.segments]
      segments[i] = updatedSeg
      return { ...prev, segments }
    })
    // Phase D.2 — Trigger 2: DEM fill after control point drag (geometry changed).
    void Promise.resolve().then(() => {
      _fillOffroadRef.current?.(updatedSeg)
    })
  }, [])

  const insertControlPoint = useCallback((key: SegmentKey, afterCpIndex: number, latlng: [number, number]) => {
    const s = _stateRef.current
    const idx = s.segments.findIndex(seg => seg.from_waypoint === key.from && seg.to_waypoint === key.to)
    if (idx < 0) return
    const seg = { ...s.segments[idx] }
    const cps = [...(seg.control_points ?? [])]
    cps.splice(afterCpIndex + 1, 0, latlng)
    seg.control_points = cps
    const updatedSeg = rebuildOffroadGeometry(seg)
    updateState(prev => {
      const i = prev.segments.findIndex(sg => sg.from_waypoint === key.from && sg.to_waypoint === key.to)
      if (i < 0) return prev
      const segments = [...prev.segments]
      segments[i] = updatedSeg
      return { ...prev, segments }
    })
    // Phase D.2 — Trigger 2: DEM fill after control point insert.
    void Promise.resolve().then(() => {
      _fillOffroadRef.current?.(updatedSeg)
    })
  }, [])

  const removeControlPoint = useCallback((key: SegmentKey, cpIndex: number) => {
    const s = _stateRef.current
    const idx = s.segments.findIndex(seg => seg.from_waypoint === key.from && seg.to_waypoint === key.to)
    if (idx < 0) return
    const seg = { ...s.segments[idx] }
    const cps = [...(seg.control_points ?? [])]
    if (cpIndex < 0 || cpIndex >= cps.length) return
    cps.splice(cpIndex, 1)
    seg.control_points = cps
    const updatedSeg = rebuildOffroadGeometry(seg)
    updateState(prev => {
      const i = prev.segments.findIndex(sg => sg.from_waypoint === key.from && sg.to_waypoint === key.to)
      if (i < 0) return prev
      const segments = [...prev.segments]
      segments[i] = updatedSeg
      return { ...prev, segments }
    })
    // Phase D.2 — Trigger 2: DEM fill after control point removal.
    void Promise.resolve().then(() => {
      _fillOffroadRef.current?.(updatedSeg)
    })
  }, [])

  // ── Profile ─────────────────────────────────────────────────────────────────

  const setProfile = useCallback((profileConfig: ProfileConfig) => {
    updateState(s => ({ ...s, profileConfig }))
    writeStoredProfile(profileConfig.profile)
  }, [])

  const setProfileAndRecalculate = useCallback(
    async (profileConfig: ProfileConfig) => {
      const { waypoints, routingEngine, brouterProfile } = _stateRef.current
      updateState(s => {
        // Bug #4 fix: mark the active engine dirty BEFORE kicking off recompute so
        // the invariant "dirty=true iff this engine has uncomputed pending changes"
        // holds during the in-flight window. _calculateSegment clears it on completion.
        return {
          ...s,
          profileConfig,
          isCalculating: true,
          calculationError: null,
          routeStats: null,
          _statsCache: {},
          dirtyEngines: { ...s.dirtyEngines, [s.routingEngine]: true },
        }
      })
      writeStoredProfile(profileConfig.profile)
      for (let i = 0; i < waypoints.length - 1; i++) {
        await _calculateSegment(waypoints[i], waypoints[i + 1], profileConfig, routingEngine, brouterProfile)
      }
      updateState(s => ({ ...s, isCalculating: false }))
    },
    [_calculateSegment],
  )

  const setSportType = useCallback((sportType: string, subType?: string | null) => {
    updateState(s => ({ ...s, sportType, subType: subType ?? null }))
  }, [])

  const setRouteModifiers = useCallback(
    (modifiers: { isElectric?: boolean; isIndoor?: boolean; isVirtual?: boolean; isCommute?: boolean }) => {
      updateState(s => ({
        ...s,
        isElectric: modifiers.isElectric ?? s.isElectric,
        isIndoor: modifiers.isIndoor ?? s.isIndoor,
        isVirtual: modifiers.isVirtual ?? s.isVirtual,
        isCommute: modifiers.isCommute ?? s.isCommute,
      }))
    },
    [],
  )

  // ── Load route into planner ─────────────────────────────────────────────────

  const loadRoute = useCallback(
    (incomingRoute: PlannedRoute) => {
      const needsGeometryHydration = routeNeedsGeometryHydration(incomingRoute)
      const route = routeWithGeometryFallback(incomingRoute)
      // Spec Rev 2.3 §7.4 / F3: Saved routes load instantly from DB
      // (waypoints + segments + profile + enrichment). NEVER recalculateAll().
      resetScalePin()
      loadedRouteRef.current = route

      // route.profile is a string — try cache first, then fetch async
      const defaultsProfile = profileDefaultsNameForRoute(route)
      const cached = getProfileDefaults(defaultsProfile)

      // Critic #3 (BLOCKER): deserializeRouteStats sets coordinates: [].
      // MapPage memo-guard (routeStats.coordinates.length >= 2) gates the
      // SAC/MTB/VF range overlays + scale-color base — without rebuilding
      // coordinates from segment geometry here, those overlays never render
      // for loaded routes. Mirrors the merge logic in mergeSegmentStatsForState
      // (junction-dedup: skip first coord of each segment after the first).
      const routeStats = routeStatsForLoadedRoute(route)

      // Bug B (2026-04-25): mark the deserialized profile as "segments"-grade
      // so the effectiveProfile-sync useEffect's truncation-guard knows the
      // current prev is full-resolution and rejects shorter dem-fallback
      // candidates that may briefly appear during user edits.
      if (route.elevation_profile != null && route.elevation_profile.length > 0) {
        _prevSourceRef.current = 'segments'
      }

      const skipBadRouterFetch = capabilitiesLoadedRef.current && !badRouterAvailableRef.current
      if (cached) {
        usingFallbackProfileRef.current = false
      } else if (skipBadRouterFetch) {
        usingFallbackProfileRef.current = true
      }

      updateState(s => ({
        ...s,
        waypoints: route.waypoints,
        segments: route.segments,
        // profileConfig: use cached if present; when BadRouter is known unavailable,
        // preserve the loaded route's profile name as a lightweight fallback config.
        profileConfig: cached ?? (skipBadRouterFetch ? { profile: defaultsProfile } : s.profileConfig),
        sportType: route.sport_type,
        subType: route.sub_type ?? null,
        isElectric: route.is_electric ?? false,
        isIndoor: route.is_indoor ?? false,
        isVirtual: route.is_virtual ?? false,
        isCommute: route.is_commute ?? false,
        isCalculating: false,
        calculationError: null,
        editingRouteId: route.id,
        editingRouteVersion: route.version ?? null,
        // Spec §6.2 / §7.4: hydrate effectiveProfile + routeStats from DB.
        effectiveProfile: route.elevation_profile ?? null,
        routeSchemaVersion: route.route_schema_version ?? 0,
        routeStats,
        _statsCache: {},
        lazyFillInProgress: false,
        lazyFillPendingSave: false,
        // Bug B (2026-04-24): treat the loaded geometry as already rendered by
        // the persisted engine (or current selection for legacy routes without
        // routing_engine). Also seed routingEngine so the engine-toggle UI
        // reflects the engine that actually produced the saved geometry.
        // regression case (2026-04-24): seed from route.routing_engine, not s.routingEngine.
        routingEngine: (route.routing_engine ?? s.routingEngine) as typeof s.routingEngine,
        lastRenderedEngine: (route.routing_engine ?? s.routingEngine) as typeof s.routingEngine,
        dirtyEngines: { badrouter: false, brouter: false },
      }))

      if (!cached && !skipBadRouterFetch) {
        // Profile defaults were not in cache — fetch them (does NOT trigger
        // recalculateAll; Spec §7.4 forbids it on load).
        fetchProfileDefaults(defaultsProfile)
          .then(resp => {
            cacheServerDefaults(defaultsProfile, resp)
            // Race-guard: another loadRoute may have been called while this
            // fetch was in-flight. Only apply if we're still editing THIS route.
            if (_stateRef.current.editingRouteId !== route.id) return
            const fresh = getProfileDefaults(defaultsProfile)
            if (!fresh) return
            usingFallbackProfileRef.current = false
            updateState(s => ({ ...s, profileConfig: fresh }))
          })
          .catch(err => {
            if (isFeatureUnavailableError(err)) {
              void queryClient.invalidateQueries({ queryKey: CAPABILITIES_QUERY_KEY })
              if (_stateRef.current.editingRouteId !== route.id) return
              usingFallbackProfileRef.current = true
              updateState(s => ({ ...s, profileConfig: { profile: defaultsProfile } }))
              return
            }
            addToast({
              type: 'error',
              title: t('routePlanner.hook.profileDefaultsLoadFailed'),
              message: t('routePlanner.hook.profileLoadFailedMessage', { profile: defaultsProfile }),
              duration: 0,
            })
          })
      }

      if (needsGeometryHydration && !skipBadRouterFetch) {
        const line = lineStringFromRouteGeometry(incomingRoute)
        const from = route.waypoints[0]
        const to = route.waypoints[route.waypoints.length - 1]
        const profileConfig = cached ?? ({ profile: defaultsProfile } as ProfileConfig)
        const via = line ? sampleViaPointsFromGeometry(line) : []
        const segmentsSnapshot = route.segments

        updateState(s => {
          const newToken = (s.lazyFillToken ?? 0) + 1
          return { ...s, lazyFillInProgress: true, lazyFillToken: newToken }
        })

        // Request points in request order (from, via…, to); only the first
        // and the last stand for waypoints, the vias are sampled from the line.
        const requestPoints: [number, number][] = [from.latlng, ...via, to.latlng]
        const waypointIdAt = (i: number) => (i === 0 ? from.id : i === requestPoints.length - 1 ? to.id : undefined)
        // The saved line stays shown; the panel says why it was not recomputed.
        const failHydration = (failure: RoutingFailure) =>
          updateState(s =>
            s.editingRouteId === route.id && s.segments === segmentsSnapshot
              ? {
                  ...s,
                  lazyFillInProgress: false,
                  calculationError: routingCalculationError(
                    failure,
                    // A saved line is always recomputed with the built-in router.
                    'badrouter',
                    'saved_route',
                    from,
                    to,
                    requestPoints,
                    waypointIdAt,
                  ),
                }
              : s,
          )

        void computeInternalRoute(from.latlng, to.latlng, profileConfig, via)
          .then(result => {
            const failure = routingFailureOf(result)
            if (failure) {
              failHydration(failure)
              return
            }
            const feature = result.features[0]
            const props = feature.properties ?? {}

            const hydratedSegment = buildSegmentFromFeature(from, to, feature, props.fallback === true)
            const hydratedStats = extractRouteStatsFromFeature(feature)

            updateState(s => {
              if (s.editingRouteId !== route.id || s.segments !== segmentsSnapshot) {
                return { ...s, lazyFillInProgress: false }
              }
              return {
                ...s,
                segments: [hydratedSegment],
                routeStats: hydratedStats,
                effectiveProfile:
                  buildCombinedProfileFromSegments([hydratedSegment], route.waypoints) ?? s.effectiveProfile,
                routeSchemaVersion: 1,
                lazyFillInProgress: false,
                lazyFillPendingSave: true,
              }
            })
          })
          .catch(() => {
            failHydration({ status: 'error', pointIndices: [] })
          })
        return
      }

      // ── Pre-T0 Migration (Phase E / Spec §5.3-5.5) ────────────────────────────
      // Only migrate when the route needs it — T0 steady-state routes are
      // served with route_schema_version=1 and all segments having profiles,
      // so needsMigration returns false and we skip this entire path.
      // Note: segments + lazyFillInProgress=false are already set by the update
      // above, so the no-migration path is a plain return.
      if (!needsMigration(route)) return

      // Snapshot the segments-array reference BEFORE the await.
      // Any user mutation (moveWaypoint/add/delete → _calculateSegment replaces
      // the segments array) will break the === check in the post-await callback.
      const segmentsSnapshot = route.segments

      // Token-counter prevents a concurrent loadRoute(R2) from overwriting an
      // in-flight loadRoute(R1) migration result.
      const expectedToken = (_stateRef.current.lazyFillToken ?? 0) + 1
      updateState(s => ({ ...s, lazyFillInProgress: true, lazyFillToken: expectedToken }))

      void (async () => {
        let migratedSegments: RouteSegment[]
        try {
          migratedSegments = await migrateRouteCached(route)
        } catch {
          // DEM endpoint unavailable or migration error: silent graceful degradation.
          // Toast is shown so the user knows the profile may be incomplete.
          addToast({
            type: 'error',
            title: t('routePlanner.hook.elevationMigrationFailed'),
            message: t('routePlanner.hook.elevationMigrationIncomplete'),
            duration: 0,
          })
          updateState(s => {
            if (s.lazyFillToken !== expectedToken || s.segments !== segmentsSnapshot) return s
            return { ...s, lazyFillInProgress: false }
          })
          return
        }

        updateState(s => {
          // Race-guard: user triggered a segment mutation or a newer loadRoute
          // incremented the token while migration was in-flight → discard.
          if (s.lazyFillToken !== expectedToken || s.segments !== segmentsSnapshot) {
            return { ...s, lazyFillInProgress: false }
          }
          // Migration is strictly read-only (Spec §5.4): do NOT set
          // lazyFillPendingSave=true. The next explicit user save will persist
          // the filled profiles and set route_schema_version=1 server-side.
          return {
            ...s,
            segments: migratedSegments,
            lazyFillInProgress: false,
          }
        })
      })()
    },
    [addToast, queryClient, t],
  )

  const loadRouteDraft = useCallback(
    (incomingRoute: PlannedRoute) => {
      const route = routeWithGeometryFallback(incomingRoute)
      resetScalePin()
      loadedRouteRef.current = null

      const defaultsProfile = profileDefaultsNameForRoute(route)
      const cached = getProfileDefaults(defaultsProfile)
      const routeStats = routeStatsForLoadedRoute(route)
      const segmentsSnapshot = route.segments

      if (route.elevation_profile != null && route.elevation_profile.length > 0) {
        _prevSourceRef.current = 'segments'
      }

      const skipBadRouterFetch = capabilitiesLoadedRef.current && !badRouterAvailableRef.current
      if (cached) {
        usingFallbackProfileRef.current = false
      } else if (skipBadRouterFetch) {
        usingFallbackProfileRef.current = true
      }

      updateState(s => ({
        ...s,
        waypoints: route.waypoints,
        segments: route.segments,
        profileConfig: cached ?? (skipBadRouterFetch ? { profile: defaultsProfile } : s.profileConfig),
        sportType: route.sport_type,
        subType: route.sub_type ?? null,
        isElectric: route.is_electric ?? false,
        isIndoor: route.is_indoor ?? false,
        isVirtual: route.is_virtual ?? false,
        isCommute: route.is_commute ?? false,
        isCalculating: false,
        calculationError: null,
        editingRouteId: null,
        editingRouteVersion: null,
        effectiveProfile: route.elevation_profile ?? null,
        routeSchemaVersion: null,
        routeStats,
        _statsCache: {},
        lazyFillInProgress: false,
        lazyFillPendingSave: false,
        routingEngine: (route.routing_engine ?? s.routingEngine) as typeof s.routingEngine,
        lastRenderedEngine: (route.routing_engine ?? s.routingEngine) as typeof s.routingEngine,
        dirtyEngines: { badrouter: false, brouter: false },
      }))

      if (!cached && !skipBadRouterFetch) {
        fetchProfileDefaults(defaultsProfile)
          .then(resp => {
            cacheServerDefaults(defaultsProfile, resp)
            const s = _stateRef.current
            if (s.editingRouteId !== null || s.segments !== segmentsSnapshot) return
            const fresh = getProfileDefaults(defaultsProfile)
            if (!fresh) return
            usingFallbackProfileRef.current = false
            updateState(prev => ({ ...prev, profileConfig: fresh }))
          })
          .catch(err => {
            if (isFeatureUnavailableError(err)) {
              void queryClient.invalidateQueries({ queryKey: CAPABILITIES_QUERY_KEY })
              const s = _stateRef.current
              if (s.editingRouteId !== null || s.segments !== segmentsSnapshot) return
              usingFallbackProfileRef.current = true
              updateState(prev => ({ ...prev, profileConfig: { profile: defaultsProfile } }))
              return
            }
            addToast({
              type: 'error',
              title: t('routePlanner.hook.profileDefaultsLoadFailed'),
              message: t('routePlanner.hook.profileLoadFailedMessage', { profile: defaultsProfile }),
              duration: 0,
            })
          })
      }
    },
    [addToast, queryClient, t],
  )

  // Load waypoints into the planner without creating/linking a saved route.
  const loadWaypoints = useCallback((waypoints: RouteWaypoint[]) => {
    loadedRouteRef.current = null
    updateState(s => ({
      ...s,
      waypoints,
      segments: [],
      isCalculating: false,
      calculationError: null,
      editingRouteId: null,
      editingRouteVersion: null,
      routeStats: null,
      _statsCache: {},
      routeSchemaVersion: null,
    }))
  }, [])

  // Load a route suggestion directly as a segment — no re-routing.
  // Takes the full geojson LineString geometry from the backend suggestion and
  // stores it as a single 'routed' segment with backend-provided metrics.
  // This prevents the previous bug where only 3 waypoints were extracted and
  // the segment router re-calculated a completely different route.
  const loadSuggestion = useCallback((s: RouteSuggestion) => {
    // I3 invariant: must remain first; the ComparisonPanel apply flow depends on this reset.
    resetScalePin()
    loadedRouteRef.current = null
    const firstFeature = s.geojson?.features?.[0]
    const coords = firstFeature?.geometry?.coordinates as number[][] | undefined
    if (!coords || coords.length < 2) {
      updateState(st => ({
        ...st,
        calculationError: { kind: 'message', message: t('routePlanner.hook.invalidSuggestionGeometry') },
      }))
      return
    }

    const startWp: RouteWaypoint = {
      id: crypto.randomUUID(),
      latlng: [coords[0][1], coords[0][0]],
      type: 'start',
    }
    const endWp: RouteWaypoint = {
      id: crypto.randomUUID(),
      latlng: [coords[coords.length - 1][1], coords[coords.length - 1][0]],
      type: 'end',
    }

    // Critic #15 (MAJOR): extract per-segment elevation_profile from the
    // feature's properties so that buildCombinedProfileFromSegments returns
    // a non-null profile and the useEffect-sync does NOT trigger an unnecessary
    // /elevation/profile fallback (the data is already in this response).
    // Mirrors buildSegmentFromFeature parsing logic.
    const featureProps = (firstFeature?.properties ?? {}) as Record<string, unknown>
    const rawSubSegments = featureProps['segments']
    const subSegments = Array.isArray(rawSubSegments) ? (rawSubSegments as RouteSubSegment[]) : undefined
    const rawSegProfile = featureProps['elevation_profile']
    let segElevationProfile: RouteElevationPoint[] | undefined
    if (Array.isArray(rawSegProfile) && rawSegProfile.length > 0) {
      const filtered = rawSegProfile
        .filter(
          // ele_m may be null (DEM coverage gap — Spec §6 Class A). Pass null through
          // so the chart can render an honest gap rather than interpolating fake heights.
          (pt): pt is { dist_m: number; ele_m: number | null } =>
            pt != null &&
            typeof pt === 'object' &&
            typeof (pt as { dist_m?: unknown }).dist_m === 'number' &&
            ((pt as { ele_m?: unknown }).ele_m === null || typeof (pt as { ele_m?: unknown }).ele_m === 'number'),
        )
        .map(pt => ({ dist_m: pt.dist_m, ele_m: pt.ele_m }))
      if (filtered.length > 0) segElevationProfile = filtered
    }

    const segment: RouteSegment = {
      from_waypoint: startWp.id,
      to_waypoint: endWp.id,
      mode: 'routed',
      geometry: {
        type: 'LineString',
        coordinates: coords,
      },
      control_points: [],
      smooth: false,
      distance_m: s.distance_m,
      elevation_gain: s.ascent_m,
      elevation_loss: s.descent_m,
      sub_segments: subSegments,
      elevation_profile: segElevationProfile,
    }

    // V6 retrofit source 2: take stats directly from the suggestion and cache them synthetically.
    const suggestionCoords = (s.geojson?.features?.[0]?.geometry?.coordinates ?? []) as number[][]
    const statsFromSuggestion: RouteStats = {
      forest_pct: s.forest_pct ?? null,
      protected_pct: s.protected_pct ?? null,
      forest_ranges: s.forest_ranges ?? null,
      protected_ranges: s.protected_ranges ?? null,
      sac_ranges: s.sac_ranges ?? null,
      mtb_ranges: s.mtb_ranges ?? null,
      vf_ranges: s.vf_ranges ?? null,
      vf_unknown_ranges: s.vf_unknown_ranges ?? null,
      summits_passed: s.summits_passed ?? null,
      coordinates: suggestionCoords,
    }
    const synthKey = `${startWp.id}:${endWp.id}`

    updateState(st => ({
      ...st,
      waypoints: [startWp, endWp],
      segments: [segment],
      _statsCache: { [synthKey]: statsFromSuggestion },
      routeStats: statsFromSuggestion, // no shift needed: single segment, coordOffset=0
      editingRouteId: null,
      editingRouteVersion: null,
      routeSchemaVersion: null,
      calculationError: null,
      isCalculating: false,
      routingEngine: 'badrouter',
      lastRenderedEngine: 'badrouter',
      dirtyEngines: { ...st.dirtyEngines, badrouter: false },
      // Critic #4 (MAJOR): hydrate effectiveProfile from suggestion top-level.
      // Top-level is authoritative (Spec §6.4), per-feature is for per-segment
      // wiring (already done via segElevationProfile above).
      effectiveProfile: s.elevation_profile ?? null,
    }))
    // Bug B (2026-04-25): suggestion delivers a full top-level profile —
    // mark as 'segments'-grade for the truncation-guard.
    if (s.elevation_profile != null && s.elevation_profile.length > 0) {
      _prevSourceRef.current = 'segments'
    }
  }, [])

  // ── Clear ───────────────────────────────────────────────────────────────────

  const clear = useCallback(() => {
    loadedRouteRef.current = null
    updateState(s => ({
      ...INITIAL_STATE,
      profileConfig: s.profileConfig,
      sportType: s.sportType,
      subType: s.subType,
      isElectric: s.isElectric,
      isIndoor: s.isIndoor,
      isVirtual: s.isVirtual,
      isCommute: s.isCommute,
      routingEngine: s.routingEngine,
      brouterProfile: s.brouterProfile,
    }))
  }, [])

  const clearError = useCallback(() => {
    updateState(s => ({ ...s, calculationError: null }))
  }, [])

  // ── Routing engine ──────────────────────────────────────────────────────────

  const setRoutingEngine = useCallback(
    async (engine: RoutingEngine) => {
      if (engine === 'badrouter' && capabilitiesQuery.data && !featureAvailable(capabilitiesQuery.data, 'badrouter')) {
        const reason = featureReason(capabilitiesQuery.data, 'badrouter') ?? t('routePlanner.hook.notAvailable')
        addToast({
          type: 'error',
          title: t('routePlanner.hook.badRouterUnavailable'),
          message: t('routePlanner.hook.savedBadRouterVisibleOnly', { reason }),
          duration: 5000,
        })
        return
      }
      // Bug B (2026-04-24): switching engines on a LOADED saved route must not
      // wipe its persisted geometry — display-only swap unless the target
      // engine has pending profile/setting changes since the last render.
      // FRESH planning (editingRouteId === null) keeps the original behaviour:
      // recompute so the user can compare engines on a route they're building.
      //
      // The recompute decision is made from the latest state before any update,
      // never from values taken out of a state updater.
      const latest = _stateRef.current
      if (latest.routingEngine === engine) return

      const isLoadedRoute = latest.editingRouteId !== null
      const hasSegments = latest.segments.length > 0
      const targetEngineDirty = latest.dirtyEngines[engine]
      const needsRecompute = !(isLoadedRoute && hasSegments && !targetEngineDirty)
      const recomputeArgs =
        needsRecompute && latest.profileConfig
          ? { wps: latest.waypoints, cfg: latest.profileConfig, profile: latest.brouterProfile }
          : null

      if (!needsRecompute) {
        // Display-only: keep saved geometry visible, just swap the engine flag.
        updateState(s => ({ ...s, routingEngine: engine }))
        return
      }

      updateState(s => ({
        ...s,
        routingEngine: engine,
        segments: [],
        isCalculating: true,
        calculationError: null,
        routeStats: null,
        _statsCache: {},
      }))

      if (!recomputeArgs) {
        updateState(s => ({ ...s, isCalculating: false }))
        return
      }
      // Pass the new engine value explicitly; recomputeArgs was read before the
      // engine changed.
      for (let i = 0; i < recomputeArgs.wps.length - 1; i++) {
        await _calculateSegment(
          recomputeArgs.wps[i],
          recomputeArgs.wps[i + 1],
          recomputeArgs.cfg,
          engine,
          recomputeArgs.profile,
        )
      }
      updateState(s => ({
        ...s,
        isCalculating: false,
        lastRenderedEngine: engine,
        dirtyEngines: { ...s.dirtyEngines, [engine]: false },
      }))
    },
    [_calculateSegment, capabilitiesQuery.data, addToast, t],
  )

  const setBrouterProfile = useCallback(
    async (profile: string) => {
      // The recompute decision is made from the latest state before any update,
      // never from values taken out of a state updater.
      const latest = _stateRef.current
      const isActiveBrouter = latest.routingEngine === 'brouter'
      const canRecompute = isActiveBrouter && latest.waypoints.length >= 2 && latest.profileConfig !== null
      const recomputeArgs =
        canRecompute && latest.profileConfig ? { wps: latest.waypoints, cfg: latest.profileConfig } : null

      if (canRecompute) {
        updateState(s => ({
          ...s,
          brouterProfile: profile,
          segments: [],
          isCalculating: true,
          calculationError: null,
          routeStats: null,
          _statsCache: {},
          dirtyEngines: { ...s.dirtyEngines, brouter: true },
        }))
      } else {
        // Inactive engine OR not enough waypoints: just flag dirty.
        updateState(s => ({
          ...s,
          brouterProfile: profile,
          dirtyEngines: { ...s.dirtyEngines, brouter: true },
        }))
      }

      if (!recomputeArgs) return
      for (let i = 0; i < recomputeArgs.wps.length - 1; i++) {
        await _calculateSegment(recomputeArgs.wps[i], recomputeArgs.wps[i + 1], recomputeArgs.cfg, 'brouter', profile)
      }
      updateState(s => ({
        ...s,
        isCalculating: false,
        lastRenderedEngine: 'brouter',
        dirtyEngines: { ...s.dirtyEngines, brouter: false },
      }))
    },
    [_calculateSegment],
  )

  /**
   * Bug B (2026-04-24): Public API to flag an engine as having pending
   * profile/setting changes. UI panels that mutate engine-specific settings
   * (e.g. BadRouter slider panel, BRouter profile selector) call this so
   * a subsequent engine-switch back to that engine triggers a recompute
   * instead of a stale display-only swap.
   *
   * No-op when engine === currently active engine AND profile/settings are
   * already in lockstep with the rendered geometry — callers may invoke
   * defensively without checking.
   */
  // ── Save mutation ────────────────────────────────────────────────────────────

  // Captured synchronously in mutationFn so onSuccess can tell update vs. create.
  const wasUpdateRef = useRef(false)
  // Captured synchronously in mutationFn so onSuccess can detect a concurrent
  // loadRoute() that replaced editingRouteId while the PATCH was in-flight.
  const savingRouteIdRef = useRef<string | null>(null)

  const saveRouteMutation = useMutation({
    mutationFn: (overrides: Partial<PlannedRoute>) => {
      // The latest state, so a save right after another change saves that change.
      const latest = _stateRef.current
      const totals = segmentTotals(latest.segments)
      if (!latest.profileConfig) {
        addToast({
          type: 'error',
          title: t('routePlanner.hook.routeNotReadyToSave'),
          message: t('routePlanner.hook.profileDefaultsNotLoaded'),
          duration: 0,
        })
        return Promise.reject(new Error('profileConfig not loaded'))
      }
      // Build combined LineString geometry from all segments. Backend requires
      // geometry_geojson (non-empty GeoJSON) — without it, ST_GeomFromGeoJSON('')
      // fails with SQLSTATE XX000 "unexpected end of data".
      // Sort by waypoint order as a safety net (segments are normally kept
      // sorted by the _calculateSegment sort, but old/corrupted saved routes may
      // load with a wrong order before recalculation completes).
      const wpOrder = new Map(latest.waypoints.map((wp, i) => [wp.id, i]))
      const sortedSegments = [...latest.segments].sort(
        (a, b) => (wpOrder.get(a.from_waypoint) ?? Infinity) - (wpOrder.get(b.from_waypoint) ?? Infinity),
      )
      const combinedCoords = sortedSegments.flatMap(seg => seg.geometry?.coordinates ?? [])
      if (combinedCoords.length < 2) {
        addToast({
          type: 'error',
          title: t('routePlanner.hook.routeCannotBeSaved'),
          message: t('routePlanner.hook.routeMissingGeometry'),
          duration: 0,
        })
        return Promise.reject(new Error('route has no geometry'))
      }
      const geometryGeoJSON = JSON.stringify({
        type: 'LineString',
        coordinates: combinedCoords,
      })

      const profilePayload: RouteElevationPoint[] | null =
        latest.effectiveProfile && latest.effectiveProfile.length > 0 ? latest.effectiveProfile : null

      const enrichmentPayload: Record<string, unknown> | null = latest.routeStats
        ? { enrichment_version: 1, ...serializeRouteStats(latest.routeStats) }
        : null

      const payload: Partial<PlannedRoute> = {
        waypoints: latest.waypoints,
        segments: latest.segments,
        geometry_geojson: geometryGeoJSON,
        profile: latest.profileConfig.profile,
        sport_type: latest.sportType,
        sub_type: latest.subType,
        is_electric: latest.isElectric,
        is_indoor: latest.isIndoor,
        is_virtual: latest.isVirtual,
        is_commute: latest.isCommute,
        total_distance_m: totals.distance_m,
        total_elevation_gain: totals.elevation_gain,
        total_elevation_loss: totals.elevation_loss,
        elevation_profile: profilePayload,
        enrichment: enrichmentPayload,
        routing_engine: latest.routingEngine,
        ...overrides,
      }
      wasUpdateRef.current = latest.editingRouteId !== null
      savingRouteIdRef.current = latest.editingRouteId
      if (latest.editingRouteId !== null) {
        return updateRoute(latest.editingRouteId, payload)
      }
      return createRoute(payload)
    },
    onSuccess: saved => {
      // Cache invalidation always fires, regardless of any race.
      queryClient.invalidateQueries({ queryKey: ['routes'] })
      queryClient.invalidateQueries({ queryKey: ['route', saved.id] })
      updateState(s => {
        // Guard against concurrent loadRoute(): read editingRouteId from the
        // *current* state snapshot (not the stale closure) so we catch any
        // route swap that happened while the PATCH was in-flight.
        // If we were updating route X and state now shows a different route, skip
        // the editingRouteId / lazyFill updates — they belong to the new route.
        const idDrifted = wasUpdateRef.current && s.editingRouteId !== savingRouteIdRef.current
        if (idDrifted) {
          return s
        }
        return {
          ...s,
          editingRouteId: saved.id,
          editingRouteVersion: saved.version ?? s.editingRouteVersion,
          routeSchemaVersion: saved.route_schema_version ?? 1,
          lazyFillPendingSave: false, // Spec §7.2: reset after successful save
          // Bump token to invalidate any in-flight lazy-fill whose resolve would
          // otherwise re-set lazyFillPendingSave=true after we cleared it here.
          // The lazy-fill state update checks s.lazyFillToken === expectedToken
          // and no-ops on mismatch, so it silently discards the stale update.
          lazyFillToken: (s.lazyFillToken ?? 0) + 1,
        }
      })
      if (wasUpdateRef.current) {
        addToast({
          type: 'success',
          title: t('routePlanner.save.updated'),
          message: saved.name || undefined,
        })
      }
    },
    onError: err => {
      // 412 Precondition Failed: another tab (or a concurrent backend flow)
      // changed this route since we loaded it. The server returns the current
      // resource state in the body so the user can reload without a separate
      // GET — we surface a toast with a reload action that swaps the planner
      // state to the server-side truth and discards local edits.
      // v1: no merge UI; the user picks reload-or-keep-editing.
      //
      // The ETag cache is NOT updated here (apiClient no longer does it either).
      // It is only advanced when the user explicitly accepts the conflict body by
      // clicking reload. This prevents a second save of the stale local
      // state from silently overwriting the concurrent change with the fresh ETag.
      const apiErr = err as { status?: number; json?: Record<string, unknown>; serverETag?: string } | null
      if (apiErr && apiErr.status === 412 && apiErr.json) {
        const serverRoute = apiErr.json as unknown as PlannedRoute
        const conflictETag = apiErr.serverETag
        const conflictRouteId = savingRouteIdRef.current
        addToast({
          type: 'warning',
          title: t('routePlanner.hook.routeChangedElsewhere'),
          message: t('routePlanner.hook.routeChangedElsewhereMessage'),
          duration: 0,
          action: {
            label: t('routePlanner.hook.reload'),
            onClick: () => {
              // Advance the ETag cache to the server's current version so the
              // next save (after the user edits the freshly loaded state) uses
              // the correct precondition token.
              if (conflictETag && conflictRouteId) {
                storeETagForPath(`/routes/${conflictRouteId}`, conflictETag)
              }
              loadRoute(serverRoute)
            },
          },
        })
      }
    },
  })

  const forceMigrateAndSave = useCallback(async (): Promise<PlannedRoute | null> => {
    const loadedRoute = loadedRouteRef.current
    if (!loadedRoute) return null

    const { waypoints, segments, effectiveProfile } = _stateRef.current
    const routeForMigration: PlannedRoute = {
      ...loadedRoute,
      waypoints,
      segments,
      elevation_profile: effectiveProfile,
    }
    const migratedSegments = await migrateRouteCached(routeForMigration)
    const migratedProfile = buildCombinedProfileFromSegments(migratedSegments, waypoints)

    updateState(s => ({
      ...s,
      segments: migratedSegments,
      effectiveProfile: migratedProfile,
      routeSchemaVersion: 1,
      lazyFillInProgress: false,
    }))

    const saved = await saveRouteMutation.mutateAsync({
      segments: migratedSegments,
      elevation_profile: migratedProfile,
      route_schema_version: 1,
    })
    loadedRouteRef.current = saved
    return saved
  }, [saveRouteMutation])

  // ── Elevation profile (Spec §6.2 / Rev 2.3) ─────────────────────────────────
  //
  // Source 1 (primary): per-segment elevation_profile, delivered by the backend
  //   in RouteSegment.elevation_profile (Phase 2/3.1) or later loaded by lazy fill (Phase 5).
  // Source 2 (fallback): POST /elevation/profile against the combined geometry,
  //   only when NO segment carries a profile.
  // effectiveProfile is synchronized from these sources via useEffect and is the
  // single source of truth for consumers and the save path.

  // Build combined coordinate list from all segment geometries, sorted by
  // waypoint order (state.segments is normally sorted, but defensive sort here
  // covers the brief window between loadRoute and recalculateAll completing).
  //
  // Bug D fix (2026-04-25): combinedCoordinates, profileFromSegments, and
  // _totalDistMForProfile used to be recalculated on EVERY render. Quickly setting
  // multiple waypoints created constantly new array identities, causing a new
  // queryKey for elevationProfileQuery, refetches, useEffect triggers, render storms,
  // and UI jitter. useMemo binds these derivations to their real inputs only
  // (segments + waypoints).
  const { combinedCoordinates, profileFromSegments, _totalDistMForProfile } = useMemo(() => {
    const wpOrder = new Map(state.waypoints.map((wp, i) => [wp.id, i]))
    const sorted = [...state.segments].sort(
      (a, b) => (wpOrder.get(a.from_waypoint) ?? Infinity) - (wpOrder.get(b.from_waypoint) ?? Infinity),
    )
    const coords = sorted.flatMap(seg => seg.geometry?.coordinates ?? [])
    const totalDist = state.segments.reduce((acc, seg) => acc + seg.distance_m, 0)
    const profile = buildCombinedProfileFromSegments(state.segments, state.waypoints)
    return {
      combinedCoordinates: coords,
      profileFromSegments: profile,
      _totalDistMForProfile: totalDist,
    }
  }, [state.segments, state.waypoints])

  // Fallback: POST /elevation/profile only when no segment carries a profile.
  const needsBRouterFallback: boolean = profileFromSegments === null && combinedCoordinates.length >= 2

  const combinedGeometry: GeoJSON.LineString | null = useMemo(
    () => (needsBRouterFallback ? { type: 'LineString', coordinates: combinedCoordinates } : null),
    [needsBRouterFallback, combinedCoordinates],
  )

  const elevationProfileQuery = useQuery<{ profile: ElevationPoint[] }>({
    queryKey: [
      'route-elevation-profile',
      state.editingRouteId,
      combinedCoordinates.length,
      // Include first+last coordinate to detect waypoint moves with same point count
      combinedCoordinates[0]?.toString(),
      combinedCoordinates[combinedCoordinates.length - 1]?.toString(),
    ],
    queryFn: () => getElevationProfile(combinedGeometry!, { numPoints: 200 }),
    enabled: needsBRouterFallback,
    staleTime: 60 * 1000,
  })

  // Sync effectiveProfile from the two sources. Shallow-equality guard prevents
  // re-render loops: buildCombinedProfileFromSegments returns a new array each
  // render, so reference comparison alone would always trigger a state update.
  //
  // Bug B fix (2026-04-25): source tracking against elevation-profile truncation.
  // Previously, the guard protected only `editingRouteId !== null` (loaded route).
  // For a fresh route (editingRouteId=null), adding a waypoint with briefly incomplete
  // profileFromSegments (new segment without an elevation_profile field, so distAccum
  // advanced but no points were present) could let the DEM fallback (200-sample
  // resampling) win and overwrite the existing full profile.
  // New rule: when `prev` came from 'segments' and `next` comes from 'dem-fallback'
  // AND `prev.length > next.length`, reject next. Engine-agnostic.
  const nextSource: 'segments' | 'dem-fallback' | 'none' =
    profileFromSegments !== null ? 'segments' : elevationProfileQuery.data ? 'dem-fallback' : 'none'
  useEffect(() => {
    const next: RouteElevationPoint[] | null =
      profileFromSegments ??
      (elevationProfileQuery.data
        ? legacyToRouteProfile(elevationProfileQuery.data.profile, _totalDistMForProfile)
        : null)
    const s = _stateRef.current
    const prev = s.effectiveProfile
    if (prev === next) return
    if (prev === null && next === null) return
    // Perf (Wave 3, Fix 3): the equality check is intentionally O(1): length match
    // plus first/last dist_m+ele_m. This is enough for 10k-point profiles because
    // every profile modification changes either the length or the endpoint
    // (waypoint moves change distAccum at the segment transition). A full scan would
    // cost 40k comparisons per update without practical benefit.
    if (
      prev &&
      next &&
      prev.length === next.length &&
      prev[0]?.dist_m === next[0]?.dist_m &&
      prev[0]?.ele_m === next[0]?.ele_m &&
      prev[prev.length - 1]?.dist_m === next[next.length - 1]?.dist_m &&
      prev[prev.length - 1]?.ele_m === next[next.length - 1]?.ele_m
    ) {
      return
    }
    // Critic #6 (MAJOR, belt-and-suspenders): when editing a loaded route
    // and a non-null full-resolution profile is already present (from
    // route.elevation_profile or a completed lazy-fill), do NOT overwrite
    // it with a shorter candidate (e.g. a 200-sample DEM resampling).
    // The lazy-fill code-path is unaffected: it sets effectiveProfile via
    // its own state update while prev is still null, so this guard is bypassed.
    if (s.editingRouteId !== null && prev !== null && next !== null && prev.length > next.length) {
      return
    }
    // Bug B fix (2026-04-25): engine-agnostic truncation protection.
    // If the current profile came from the complete segment aggregate and the
    // new candidate is a shorter DEM fallback (200-sample resampling), this is
    // a regression. Typical symptom: a newly added segment briefly has no
    // elevation_profile, so profileFromSegments becomes null and the DEM fallback
    // wins. The previous editingRouteId guard only caught loaded routes.
    // _prevSourceRef tracks the source of the current prev profile.
    if (
      prev !== null &&
      next !== null &&
      _prevSourceRef.current === 'segments' &&
      nextSource === 'dem-fallback' &&
      prev.length > next.length
    ) {
      return
    }
    _prevSourceRef.current = nextSource
    updateState(st => ({ ...st, effectiveProfile: next }))
    // profileFromSegments is recomputed each render (new identity), but the
    // shallow-equality guard above no-ops when content is unchanged.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [state.segments, state.waypoints, elevationProfileQuery.data, _totalDistMForProfile])

  // ── Totals ──────────────────────────────────────────────────────────────────

  const totals = segmentTotals(state.segments)

  // ── Derived flags ────────────────────────────────────────────────────────────

  const canSave = state.waypoints.length >= 2 && !state.isCalculating && !saveRouteMutation.isPending

  const isDirty = state.waypoints.length > 0

  // ── Profile-gated namespace ──────────────────────────────────────────────────

  const profileState: RoutePlannerProfileState =
    state.profileConfig === null
      ? { status: 'loading' as const }
      : {
          status: 'ready' as const,
          config: state.profileConfig,
          name: state.profileConfig.profile,
          setConfig: setProfile,
          setAndRecalculate: setProfileAndRecalculate,
          recalculate: recalculateAll,
          saveRoute: (overrides?: Partial<PlannedRoute>) => saveRouteMutation.mutate(overrides ?? {}),
          saveRouteAsync: saveRouteMutation.mutateAsync,
          isSaving: saveRouteMutation.isPending,
          saveError: saveRouteMutation.error,
        }

  return {
    // ── Always-available state ─────────────────────────────────────────────
    waypoints: state.waypoints,
    segments: state.segments,
    sportType: state.sportType,
    subType: state.subType,
    isElectric: state.isElectric,
    isIndoor: state.isIndoor,
    isVirtual: state.isVirtual,
    isCommute: state.isCommute,
    isCalculating: state.isCalculating,
    calculationError: state.calculationError,
    editingRouteId: state.editingRouteId,
    editingRouteVersion: state.editingRouteVersion,
    routeSchemaVersion: state.routeSchemaVersion,
    routingEngine: state.routingEngine,
    brouterProfile: state.brouterProfile,
    totals,
    canSave,
    isDirty,

    // ── Waypoint-Management (null-tolerant) ───────────────────────────────
    addWaypoint,
    removeWaypoint,
    moveWaypoint,
    reorderWaypoints,
    insertViaWaypoint,

    // ── Segment actions (null-tolerant) ───────────────────────────────────
    calculateSegment, // no-op when profileConfig null
    toggleOffroad,
    makeSegmentOffroad,
    updateControlPoint,
    insertControlPoint,
    removeControlPoint,

    // ── Sport / Engine ────────────────────────────────────────────────────
    setSportType,
    setRouteModifiers,
    setRoutingEngine,
    setBrouterProfile,

    // ── Route lifecycle ───────────────────────────────────────────────────
    loadRoute,
    loadRouteDraft,
    loadWaypoints,
    loadSuggestion,
    clear,
    clearError,

    // ── React Query: capabilities ─────────────────────────────────────────
    capabilities: capabilitiesQuery.data ?? null,
    capabilitiesLoading: capabilitiesQuery.isLoading,

    // ── Elevation profile (Spec §6.2 / Rev 2.3) ──────────────────────────
    // Single source of truth: effectiveProfile state (see useEffect above).
    // Type: RouteElevationPoint[] — { dist_m, ele_m } in meters.
    elevationProfile: state.effectiveProfile,
    elevationProfileLoading: needsBRouterFallback && elevationProfileQuery.isLoading,

    // ── Profile-gated namespace ───────────────────────────────────────────
    profile: profileState,

    // ── Scale-Pin + Hover (SAC/MTB/VF) ────────────────────────────────────
    scalePin,
    scaleHover,
    scaleEffective,
    togglePin,
    setScaleHover,
    resetScalePin,

    // ── V6 retrofit: aggregated route stats ────────────────────────────────
    // null for the BRouter engine, no segments, or no calculated stats yet.
    routeStats: state.routeStats,

    // ── Lazy-Fill DEM (Spec §7.4) ─────────────────────────────────────────
    lazyFillPendingSave: state.lazyFillPendingSave,
    lazyFillInProgress: state.lazyFillInProgress,
    forceMigrateAndSave,
  }
}
