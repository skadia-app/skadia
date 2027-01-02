import { apiClient, apiDownload, ApiError, apiResponse, apiUpload, storeETagForPath } from './client'
import type { Tag } from './tags'
import type { ProfileConfig, SurfaceTendency } from '@/lib/routingProfiles'
import type { RouteSubSegment } from '@/lib/routeSurfaceAggregation'
import type { ModifierFilters } from '@/lib/sportPredicates'
import { setGeodataVersion } from '@/lib/mapRequestTransform'

export type { RouteSubSegment }

// === Types ===

export interface RouteWaypoint {
  id: string // UUID (frontend-generated)
  latlng: [number, number]
  type: 'start' | 'via' | 'end'
  poi_id?: number // Reference to osm_pois
  poi_name?: string // e.g. "Bettelwurfhütte (2077m)"
  poi_type?: string // e.g. "alpine_hut", "peak"
}

export interface RouteSegment {
  from_waypoint: string // Waypoint ID
  to_waypoint: string // Waypoint ID
  mode: 'routed' | 'offroad'
  gpx_original?: boolean // Original line and file elevations, including gaps
  geometry?: GeoJSON.LineString
  control_points: [number, number][] // Offroad: shape points
  smooth: boolean // Catmull-Rom spline on/off
  distance_m: number // network-only (routed edges, without approach)
  total_distance_m?: number // approach-inclusive (= ElevationProfile[last].DistM); absent for BRouter/offroad
  elevation_gain: number
  elevation_loss: number
  elevation_estimated?: boolean // true for offroad segments (no DEM lookup)
  approach_from?: number[][] // [lon, lat] pairs: click point → edge projection
  approach_to?: number[][] // [lon, lat] pairs: edge projection → click point
  sub_segments?: RouteSubSegment[] // From BadRouter GeoJSON properties.segments
  elevation_profile?: RouteElevationPoint[] | null // NEW — per-segment Frontend-State (Spec §6.2)
}

export interface RoutePhoto {
  id: string
  original_name?: string
  sort_order: number
  thumb_url?: string
  preview_url?: string
  full_url?: string
}

export interface PlannedRoute {
  id: string
  name: string
  description?: string | null // Markdown
  sport_type: string
  sub_type?: string | null
  is_electric?: boolean
  is_indoor?: boolean
  is_virtual?: boolean
  is_commute?: boolean
  difficulty?: string | null
  profile: string // Profile of the router in routing_engine
  waypoints: RouteWaypoint[]
  segments: RouteSegment[]
  total_distance_m?: number
  total_elevation_gain?: number
  total_elevation_loss?: number
  estimated_time_min?: number
  time_override: boolean
  auto_tag: boolean
  geometry_geojson?: string // ST_AsGeoJSON — present in list (simplified) and detail
  elevation_profile?: RouteElevationPoint[] | null // NEW
  enrichment?: Record<string, unknown> | null // NEW (opaque JSONB-passthrough)
  routing_engine?: 'badrouter' | 'brouter' | null // NEW (Migration 000332)
  // T0-Migration gate (Spec §5.8 / Phase E). 0 = pre-T0 route (segments may
  // lack elevation_profile). 1 = T0-formatted (all segments have profiles).
  // Absent from old server responses — treat as 0 via `?? 0`.
  route_schema_version?: number
  version?: number
  photos: RoutePhoto[]
  tags: Tag[]
  created_at: string
  updated_at: string
}

export type RoutePublicationVisibility = 'private' | 'shared' | 'public'
export type RoutePublishPolicy =
  'new_course' | 'new_version_same_course' | 'continue_equivalence_group' | 'new_equivalence_group'
export type RouteEquivalenceDecision = 'version_specific' | 'new_group' | 'continue_group'

export interface CreateRouteSnapshotResponse {
  snapshot_id: string
  snapshot_hash: string
  geometry_hash: string
  source_route_version: number
}

export interface PublishRouteCourseRequest {
  route_snapshot_id: string
  source_route_version: number
  publish_policy?: RoutePublishPolicy
  equivalence_decision?: RouteEquivalenceDecision
  visibility?: RoutePublicationVisibility
  access_scope_id?: string | null
  compatibility_preset?: 'standard' | 'trail' | 'lap' | string
  target_publication_id?: string | null
  target_course_segment_id?: string | null
  target_course_segment_version_id?: string | null
  compatibility_evidence?: Record<string, unknown>
  operation_id: string
  /** answers the 409 that showing a segment in a privacy zone returns; holds for this request only */
  privacy_zone_confirmed?: boolean
}

export interface PublishRouteCourseResponse {
  publication_id: string
  course_segment_id: string
  course_segment_version_id: string
}

export interface CreateRoutePublicationPrivacyReviewRequest {
  route_snapshot_id: string
  source_route_version: number
  audience_class: Extract<RoutePublicationVisibility, 'shared' | 'public'>
  owner_confirmed: boolean
}

export interface CreateRoutePublicationPrivacyReviewResponse {
  route_snapshot_id: string
  audience_class: Extract<RoutePublicationVisibility, 'shared' | 'public'>
  review_hash: string
  component_states?: Partial<Record<RoutePublicationPrivacyComponent, RoutePublicationPrivacyState>>
}

export type RoutePublicationPrivacyComponent =
  | 'route_name'
  | 'description'
  | 'waypoints'
  | 'source_metadata'
  | 'geometry'
  | 'enrichment'
  | 'media_pointer'
  | 'overall'

export type RoutePublicationPrivacyState = 'unknown' | 'safe' | 'requires_confirmation' | 'confirmed' | 'blocked'

export interface ForkRouteRequest {
  name: string
  source_route_version: number
  operation_id: string
}

export interface ForkRouteResponse {
  route_id: string
  relationship_id: string
}

export interface CreateRouteRelationshipRequest {
  target_route_id: string
  relation_type: 'variant_of' | 'derived_from'
  operation_id: string
}

export interface CreateRouteRelationshipResponse {
  relationship_id: string
}

export interface CreateRouteCourseRelationshipRequest {
  target_publication_id: string
  relation_type: 'variant_of' | 'derived_from'
  operation_id: string
}

export interface CreateRouteCourseRelationshipResponse {
  relationship_id: string
}

// Open index signature: backend /capabilities may return additional boolean fields
// that are not known at compile time (e.g. future capabilities added server-side).
// Named fields are optional (undefined = not advertised by this backend build) and
// kept for IDE autocomplete; callers should treat absent keys as false.
export interface Capabilities {
  deployment_profile?: 'core' | 'full' | string
  deployment_profile_source?: 'implicit_legacy' | 'env' | string
  storage_mode?: 'local' | 's3-local-garage' | 's3-external' | string
  storage_backend?: 'local' | 's3' | string
  features?: Record<string, CapabilityFeatureState | undefined>
  routing?: boolean
  brouter?: boolean
  badrouter?: boolean
  offline_map?: boolean
  surface_enrichment?: boolean
  dem_correction?: boolean
  isochrone?: boolean
  route_suggestion?: boolean
  ml_service?: boolean
  import_path_enabled?: boolean
  /** Counter raised by every change of geodata files or map data tables; cache key for tile requests. */
  geodata_version?: number
  [k: string]: boolean | string | number | Record<string, CapabilityFeatureState | undefined> | undefined
}

export interface CapabilityFeatureState {
  configured: boolean
  available: boolean
  reason?: string
}

export interface POIResult {
  name: string
  type: string
  ele?: number
  latlng: [number, number]
  osm_id: number
}

export interface ElevationPoint {
  fraction: number
  elevation: number | null
}

// NEW — Route-Response-Profile, distinct vom /elevation/profile-Endpoint-Type
export interface RouteElevationPoint {
  dist_m: number
  ele_m: number | null // null for NoData / coverage gap (Spec §6 Class A)
}

// Legacy → Route-Profile Converter (for BRouter save-path fallback).
// null elevation is preserved as-is — do NOT substitute 0 or any sentinel
// (buildProfile handles nulls by skipping those points).
export function legacyToRouteProfile(points: ElevationPoint[], totalDistM: number): RouteElevationPoint[] {
  return points.map(pt => ({
    dist_m: pt.fraction * totalDistM,
    ele_m: pt.elevation,
  }))
}

export interface IsochronePolygon {
  minutes: number
  geometry: GeoJSON.Polygon
}

export interface IsochronePOI {
  name: string
  type: string
  lat: number
  lng: number
  osm_id?: number
  minutes: number
}

export interface IsochroneResult {
  polygons: IsochronePolygon[]
  pois: IsochronePOI[]
  truncated?: boolean
}

export interface LandscapePreferences {
  forest: number // 0-10
  water: number // 0-10
  protected: number // 0-10
  low_noise: number // 0-10
  low_traffic: number // 0-10
}

export interface RouteSuggestionParams {
  ignore_path_bans?: boolean
  start: [number, number]
  end?: [number, number]
  round_trip: boolean
  direction_point?: [number, number]
  target_distance_m: number
  sport_type: string
  sub_type?: string
  modifiers?: ModifierFilters
  profile_sport_override?: boolean
  profile?: string
  profile_id?: string
  profile_config?: ProfileConfig
  landscape_prefs?: Partial<LandscapePreferences>
  surface_tendency?: SurfaceTendency
  max_sac_scale?: number
  max_mtb_scale?: number
  target_ascent_m?: number
  ascent_tolerance_pct?: number
  max_variants?: number
}

export interface RouteSuggestionResponse {
  suggestions: RouteSuggestion[]
  coverage_available: boolean
  partial_search: boolean
}

export interface ListRoutesResponse {
  routes: PlannedRoute[]
  total: number
  limit: number
  offset: number
}

export interface ListRoutesParams {
  limit?: number
  offset?: number
  sort?: string
  sport_type?: string
  sub_type?: string
  sport_predicates?: string
  is_electric?: boolean
  is_indoor?: boolean
  is_virtual?: boolean
  is_commute?: boolean
  search?: string
}

export type RoutePublicationVisibilityMode =
  'visible_to_me' | 'public_only' | 'owner_private' | 'shared_visible_to_me' | 'public' | 'owner' | 'shared'

export interface PublishedRouteCourse {
  publication_id: string
  course_segment_id: string
  course_segment_version_id: string
  name: string
  visibility: RoutePublicationVisibility
  access_scope_id?: string | null
  sport_type: string
  sub_type?: string | null
  is_electric: boolean
  is_indoor: boolean
  is_virtual: boolean
  is_commute: boolean
  distance_m?: number | null
  elevation_gain_m?: number | null
  elevation_loss_m?: number | null
  sac_max_rank?: number | null
  mtb_max_rank?: number | null
  via_ferrata_max_rank?: number | null
  primary_surface?: string | null
  primary_way_type?: string | null
  has_variants: boolean
  published_at: string
  current_segment_version_id?: string | null
  current_segment_version_valid: boolean
}

export interface ListRoutePublicationsParams {
  limit?: number
  offset?: number
  sport_type?: string
  sub_type?: string
  visibility_mode?: RoutePublicationVisibilityMode
  sac_max_rank?: number
  mtb_max_rank?: number
  via_ferrata_max_rank?: number
  min_distance_m?: number
  max_distance_m?: number
  min_elevation_gain_m?: number
  max_elevation_gain_m?: number
  has_variants?: boolean
  link_token?: string
}

export interface ListRoutePublicationsResponse {
  courses: PublishedRouteCourse[]
  limit: number
  offset: number
}

export interface BRouterRequest {
  waypoints: [number, number][]
  profile: string
}

// === Capabilities ===

export async function getCapabilities(): Promise<Capabilities> {
  const caps = await apiClient<Capabilities>('/capabilities')
  setGeodataVersion(caps.geodata_version)
  return caps
}

// === Routes CRUD ===

export async function listRoutes(params?: ListRoutesParams): Promise<ListRoutesResponse> {
  const qsObj = new URLSearchParams()
  if (params) {
    for (const [key, value] of Object.entries(params)) {
      if (value !== undefined) qsObj.set(key, String(value))
    }
  }
  const qs = qsObj.size > 0 ? `?${qsObj.toString()}` : ''
  return apiClient(`/routes${qs}`)
}

export async function listRoutePublications(
  params?: ListRoutePublicationsParams,
): Promise<ListRoutePublicationsResponse> {
  const qsObj = new URLSearchParams()
  if (params) {
    for (const [key, value] of Object.entries(params)) {
      if (value !== undefined) qsObj.set(key, String(value))
    }
  }
  const qs = qsObj.size > 0 ? `?${qsObj.toString()}` : ''
  return apiClient(`/route-publications${qs}`)
}

export async function getRoute(id: string): Promise<PlannedRoute> {
  return apiClient(`/routes/${id}`)
}

export async function createRoute(route: Partial<PlannedRoute>): Promise<PlannedRoute> {
  const created = await apiClient<PlannedRoute>('/routes', { method: 'POST', body: route })
  bindRouteVersion(created)
  return created
}

/** Accept a created route as the basis for future writes to its individual URL. */
export function bindRouteVersion({ id, version }: Pick<PlannedRoute, 'id' | 'version'>): void {
  if (version != null) storeETagForPath(`/routes/${id}`, `"${version}"`)
}

// Only writable fields may travel with a GPX operation, even when the caller
// starts from a full server response or an edit carrying replacement consent.
const routeFields = [
  'name',
  'description',
  'sport_type',
  'sub_type',
  'is_electric',
  'is_indoor',
  'is_virtual',
  'is_commute',
  'difficulty',
  'profile',
  'geometry_geojson',
  'waypoints',
  'segments',
  'total_distance_m',
  'total_elevation_gain',
  'total_elevation_loss',
  'estimated_time_min',
  'time_override',
  'auto_tag',
  'elevation_profile',
  'enrichment',
  'routing_engine',
] as const satisfies readonly (keyof PlannedRoute)[]

type RouteFields = {
  [K in (typeof routeFields)[number]]?: K extends 'total_elevation_gain' | 'total_elevation_loss'
    ? number | null
    : PlannedRoute[K]
}

export interface CreateGpxRouteRequest {
  operation_id: string
  allow_copy?: boolean
  tag_ids?: string[]
  route: RouteFields &
    Required<Pick<PlannedRoute, 'name' | 'sport_type' | 'profile' | 'geometry_geojson' | 'waypoints' | 'segments'>>
}

export interface CreateGpxRouteResult {
  status: 201 | 200
  route: PlannedRoute & { version: number }
}

const GPX_REQUEST_BYTES = 12 * 1024 * 1024

/** Replays return the current route. Only bind its version when the editor accepts that state. */
export async function createGpxRoute(
  { operation_id, allow_copy, tag_ids, route }: CreateGpxRouteRequest,
  signal?: AbortSignal,
): Promise<CreateGpxRouteResult> {
  signal?.throwIfAborted()
  const body = {
    operation_id,
    allow_copy,
    tag_ids,
    route: Object.fromEntries(routeFields.map(key => [key, route[key]])),
  }
  if (new TextEncoder().encode(JSON.stringify(body)).byteLength > GPX_REQUEST_BYTES) {
    throw new ApiError(413, 'GPX route exceeds the JSON request limit')
  }
  const response = await apiResponse('/routes/gpx', { method: 'POST', body, signal })
  const { status } = response
  if (status !== 201 && status !== 200) throw new ApiError(status, 'Unexpected GPX creation status')
  const saved: CreateGpxRouteResult['route'] = await response.json()
  if (!saved?.id || !Number.isSafeInteger(saved.version) || saved.version < 1 || !Array.isArray(saved.tags)) {
    throw new ApiError(status, 'Incomplete GPX route response')
  }
  return { status, route: saved }
}

export type RoutePatch = RouteFields &
  Pick<PlannedRoute, 'route_schema_version'> &
  ({ gpx_edit_version?: never; replace_gpx_original?: never } | { gpx_edit_version: 1; replace_gpx_original?: true })

export async function updateRoute(id: string, route: RoutePatch): Promise<PlannedRoute> {
  return apiClient(`/routes/${id}`, { method: 'PATCH', body: route })
}

export interface RouteSportAssignment {
  route_id: string
  sport_type: string
  sub_type?: string | null
}

/** Sets the sport of imported routes that have none yet; other routes stay unchanged. */
export async function assignRouteSports(
  assignments: RouteSportAssignment[],
): Promise<{ assigned_route_ids: string[] }> {
  return apiClient('/routes/sport-assignments', { method: 'POST', body: { assignments } })
}

export async function deleteRoute(id: string): Promise<void> {
  return apiClient(`/routes/${id}`, { method: 'DELETE' })
}

export async function duplicateRoute(id: string): Promise<{ id: string }> {
  return apiClient(`/routes/${id}/duplicate`, { method: 'POST' })
}

export async function createRouteSnapshot(
  routeId: string,
  operationId: string,
  sourceRouteVersion: number,
): Promise<CreateRouteSnapshotResponse> {
  return apiClient<CreateRouteSnapshotResponse>(`/routes/${routeId}/snapshots`, {
    method: 'POST',
    body: {
      operation_id: operationId,
      source_route_version: sourceRouteVersion,
    },
  })
}

export async function publishRouteCourse(
  routeId: string,
  request: PublishRouteCourseRequest,
): Promise<PublishRouteCourseResponse> {
  return apiClient<PublishRouteCourseResponse>(`/routes/${routeId}/publish-course`, {
    method: 'POST',
    body: request,
  })
}

export async function createRoutePublicationPrivacyReview(
  routeId: string,
  request: CreateRoutePublicationPrivacyReviewRequest,
): Promise<CreateRoutePublicationPrivacyReviewResponse> {
  return apiClient<CreateRoutePublicationPrivacyReviewResponse>(`/routes/${routeId}/publication-privacy-review`, {
    method: 'POST',
    body: request,
  })
}

export async function forkRoute(routeId: string, request: ForkRouteRequest): Promise<ForkRouteResponse> {
  return apiClient<ForkRouteResponse>(`/routes/${routeId}/fork`, {
    method: 'POST',
    body: request,
  })
}

export async function createRouteRelationship(
  routeId: string,
  request: CreateRouteRelationshipRequest,
): Promise<CreateRouteRelationshipResponse> {
  return apiClient<CreateRouteRelationshipResponse>(`/routes/${routeId}/relationships`, {
    method: 'POST',
    body: request,
  })
}

export async function createRouteCourseRelationship(
  publicationId: string,
  request: CreateRouteCourseRelationshipRequest,
): Promise<CreateRouteCourseRelationshipResponse> {
  return apiClient<CreateRouteCourseRelationshipResponse>(`/route-publications/${publicationId}/relationships`, {
    method: 'POST',
    body: request,
  })
}

// === GPX Export ===

export async function exportRouteGPX(id: string): Promise<{ blob: Blob; filename?: string }> {
  return apiDownload(`/routes/${id}/gpx`)
}

// === Route Photos ===

export async function uploadRoutePhoto(routeId: string, file: File): Promise<RoutePhoto> {
  const fd = new FormData()
  fd.append('photo', file)
  return apiUpload(`/routes/${routeId}/photos`, fd)
}

export async function deleteRoutePhoto(routeId: string, photoId: string): Promise<void> {
  return apiClient(`/routes/${routeId}/photos/${photoId}`, {
    method: 'DELETE',
  })
}

export async function reorderRoutePhotos(routeId: string, photoIds: string[]): Promise<void> {
  return apiClient(`/routes/${routeId}/photos/reorder`, {
    method: 'PUT',
    body: { photo_ids: photoIds },
  })
}

// === Route Tags ===

export async function setRouteTags(routeId: string, tagIds: string[]): Promise<void> {
  return apiClient(`/routes/${routeId}/tags`, {
    method: 'PUT',
    body: { tag_ids: tagIds },
  })
}

export async function addRouteTag(routeId: string, tagId: string): Promise<void> {
  return apiClient(`/routes/${routeId}/tags/${tagId}`, { method: 'POST' })
}

export async function removeRouteTag(routeId: string, tagId: string): Promise<void> {
  return apiClient(`/routes/${routeId}/tags/${tagId}`, { method: 'DELETE' })
}

// === BRouter Proxy (Compute Route) ===

export async function computeRoute(
  waypoints: [number, number][],
  profile: string,
  signal?: AbortSignal,
): Promise<GeoJSON.FeatureCollection> {
  return apiClient('/routing/route', {
    method: 'POST',
    signal,
    body: { waypoints, profile },
  })
}

// === Elevation ===

export async function queryElevation(points: [number, number][]): Promise<{ elevations: number[]; source: string }> {
  return apiClient('/elevation/query', { method: 'POST', body: { points } })
}

export async function getElevationProfile(
  geometry: GeoJSON.LineString,
  opts: { numPoints?: number; atVertices?: boolean; signal?: AbortSignal } = {},
): Promise<{ profile: ElevationPoint[] }> {
  const body: Record<string, unknown> = { geometry }
  if (opts.atVertices) body.at_vertices = true
  else body.num_points = opts.numPoints ?? 200
  return apiClient('/elevation/profile', { method: 'POST', signal: opts.signal, body })
}

// === POI Search ===

export async function searchPOIs(q: string, types?: string, limit?: number): Promise<POIResult[]> {
  const params = new URLSearchParams({ q })
  if (types) params.set('types', types)
  if (limit !== undefined) params.set('limit', String(limit))
  return apiClient(`/search/pois?${params.toString()}`)
}

// === Isochrone ===

export async function getIsochrone(
  start: [number, number],
  minutes: number[],
  profile: string,
  poiTypes?: string[],
): Promise<IsochroneResult> {
  return apiClient('/isochrone', {
    method: 'POST',
    body: { start, minutes, profile, poi_types: poiTypes },
  })
}

// === Route from Activity ===

export async function createRouteFromActivity(activityId: string | number): Promise<PlannedRoute> {
  return apiClient(`/routes/from-activity/${activityId}`, { method: 'POST' })
}

// Returns a full unsaved route draft derived from an activity GPS track.
export async function getRouteDraftFromActivity(activityId: string | number): Promise<PlannedRoute> {
  return apiClient(`/routes/from-activity/${activityId}/draft`)
}

// Returns waypoints derived from an activity GPS track WITHOUT saving a route to DB.
export async function getWaypointsFromActivity(activityId: string | number): Promise<{ waypoints: RouteWaypoint[] }> {
  return apiClient(`/routes/from-activity/${activityId}/waypoints`)
}

// === Profile Defaults ===

/** Server-side profile defaults. null = blocked highway type or unset field. */
export interface ProfileDefaultsResponse {
  profile: string
  // Elevation
  uphill_cost: number | null
  downhill_cost: number | null
  uphill_cutoff_pct: number | null
  downhill_cutoff_pct: number | null
  elev_penalty_buffer_m: number | null
  elev_max_buffer_m: number | null
  elev_buffer_reduce: number | null
  // Difficulty
  max_sac_scale: number | null
  sac_preferred: number | null
  max_mtb_scale: number | null
  max_via_ferrata: number | null
  allow_unscaled_via_ferrata: boolean | null
  max_trail_visibility: number | null
  trail_visibility_penalty: number | null
  allow_steps: boolean | null
  allow_ferries: boolean | null
  // Enrichment weights
  surface_tendency: SurfaceTendency | null
  forest_bonus: number | null
  noise_penalty: number | null
  traffic_penalty: number | null
  protected_bonus: number | null
  // Route adherence
  cycleroute_boost: number | null
  hikeroute_boost: number | null
  // Behavior
  wet_weather: boolean | null
  path_preference: number | null
  turn_cost: number | null
  pass0_coefficient: number | null
  snap_threshold_m: number | null
  // Highway costs — null means permanently blocked for this profile
  path_cost: number | null
  track_cost: number | null
  track_grade1_cost: number | null
  track_grade2_cost: number | null
  track_grade3_cost: number | null
  track_grade4_cost: number | null
  track_grade5_cost: number | null
  footway_cost: number | null
  cycleway_cost: number | null
  bridleway_cost: number | null
  pedestrian_cost: number | null
  residential_cost: number | null
  service_cost: number | null
  unclassified_cost: number | null
  tertiary_cost: number | null
  secondary_cost: number | null
  primary_cost: number | null
}

export async function getProfileDefaults(name: string): Promise<ProfileDefaultsResponse> {
  return apiClient(`/routing/profiles/defaults/${encodeURIComponent(name)}`)
}

// === Internal Router (BadRouter) ===

export async function computeInternalRoute(
  from: [number, number],
  to: [number, number],
  config?: ProfileConfig,
  via?: [number, number][],
  signal?: AbortSignal,
  ignorePathBans = false,
): Promise<GeoJSON.FeatureCollection> {
  return apiClient('/routing/route-internal', {
    method: 'POST',
    signal,
    body: {
      from,
      to,
      ...(via && via.length > 0 ? { via } : {}),
      config: config ?? { profile: 'hiking' },
      ...(ignorePathBans && { ignore_path_bans: true }),
    },
  })
}

// === Route Suggestion ===

/** Part of a line, given by the indices of its first and last point. Neighbouring ranges share a point. */
export interface CoordRange {
  from: number
  to: number
}

export interface PassedSummit {
  osm_id: number
  /** OSM object type ('N' node, 'W' way, 'R' relation); node and way ids overlap. */
  osm_type?: string
  name: string
  ele_m: number | null
  category: 'summit' | 'pass'
  lat: number
  lng: number
  dist_m: number
}

export interface VariantDescriptor {
  key: string
  magnitude: number
  display_value?: string
}

export interface RouteSuggestion {
  ignored_path_bans_m?: number
  variant: number
  profile: string
  profile_id?: string
  profile_config?: ProfileConfig
  via_point: [number, number]

  variant_id: string
  variant_label_key: string

  /** On ways; the total also counts the approach. */
  distance_m: number
  total_distance_m: number
  ascent_m: number
  descent_m: number
  avg_flat: number

  loop_quality: 'loop' | 'partial_loop' | 'out_and_back'
  overlap_pct: number

  distance_target_achieved: boolean
  ascent_target_achieved: boolean

  variant_descriptors?: VariantDescriptor[]

  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  geojson: any // Backend sends json.RawMessage — access as geojson.features directly
  is_fallback: boolean

  forest_pct: number // 0.0–1.0
  protected_pct: number // 0.0–1.0
  forest_ranges?: CoordRange[]
  protected_ranges?: CoordRange[]
  sac_ranges?: Record<string, CoordRange[]> // keys 'T1'..'T6'
  mtb_ranges?: Record<string, CoordRange[]> // keys 'S0'..'S6'
  summits_passed?: PassedSummit[]

  // Via-Ferrata (Spec v5 §4.1.5a, Invariant I9).
  // Keys = 'K1'..'K6'. vf_unknown_ranges deckt highway=via_ferrata ohne Scale ab.
  vf_ranges?: Record<string, CoordRange[]>
  vf_unknown_ranges?: CoordRange[]

  // Spec §6.4: top-level elevation profile, authoritative source for the
  // combined chart. Same data is also present in geojson.features[i].properties
  // .elevation_profile (per-segment view). Backend handler:
  // services/api/internal/handler/route_suggestion.go:129+549.
  elevation_profile?: RouteElevationPoint[] | null
}

export async function suggestRoute(params: RouteSuggestionParams): Promise<RouteSuggestionResponse> {
  return apiClient('/routes/suggest', { method: 'POST', body: params })
}
