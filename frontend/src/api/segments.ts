import { ApiError, apiClient, apiDownload } from './client'
import type { DetectedLap } from './types'
import type { SportPredicate } from '@/lib/sportPredicates'
import type { TargetOverlaySummary } from './targetOverlays'
import { newUuid } from '@/lib/uuid'

export type SegmentVisibility = 'public' | 'private' | 'shared'
export type CourseKind = 'line' | 'checkpoint_sequence'
export type CheckpointControlRole = 'start' | 'checkpoint' | 'finish'
export type CheckpointControlPrimitive = 'point' | 'area'
export type CheckpointControlGeometryShape = 'point' | 'circle' | 'polygon' | 'multipolygon'

export interface CheckpointControl {
  id?: string
  sequence_index: number
  role: CheckpointControlRole
  primitive: CheckpointControlPrimitive
  geometry_shape: CheckpointControlGeometryShape
  label?: string
  geometry: unknown
  hit_radius_m?: number
  area_radius_m?: number
  required: boolean
}

export interface CheckpointControlSummary {
  control_count: number
  required_control_count: number
  primitive_kinds: string[]
  labels?: string[]
}

export interface CheckpointControlMapFeature {
  sequence_index: number
  role: CheckpointControlRole
  primitive: CheckpointControlPrimitive
  geometry_shape: CheckpointControlGeometryShape
  label?: string
  centroid: unknown
  geometry?: unknown
  hit_radius_m?: number
  area_radius_m?: number
  required: boolean
}

export const COURSE_LOCK_REASONS = ['lap', 'checkpoint', 'map_lift', 'from_route', 'read_only'] as const

export interface Segment {
  source_activity_id?: string
  course_editable?: boolean
  course_locked_reason?: (typeof COURSE_LOCK_REASONS)[number]
  state?: string
  versions_read_only?: boolean
  current_version_valid_from_at?: string | null
  id: string
  name: string
  segment_version_id?: string
  version_number?: number
  leaderboard_equivalence_group_id?: string
  description?: string
  sport_group: string
  segment_type: string
  segment_type_meta: Record<string, unknown>
  distance_m?: number
  elevation_gain_m?: number
  effort_count: number
  athlete_count: number
  ridden_count: number
  is_favorite: boolean
  visibility: SegmentVisibility
  access_scope_id?: string | null
  effective_permissions?: string[]
  /** only for the owner: a private zone made the segment private at this time */
  zone_hidden_at?: string
  created_by: string
  created_at: string
  track_geojson?: string
  terrain_type?: string
  climb_type?: string
  elevation_kind?: 'flat' | 'hilly' | 'uphill' | 'downhill'
  /** null = legacy match-all inside the stored sport group; [] = none; entries = tuple predicates */
  allowed_predicates?: SportPredicate[] | null
  /** true = segment can be ridden in both directions */
  bidirectional: boolean
  course_kind?: CourseKind
  control_summary?: CheckpointControlSummary
  control_map_features?: CheckpointControlMapFeature[]
  controls?: CheckpointControl[]
  overlay_summary?: TargetOverlaySummary | null
  /** Set on lifts that were imported from the map data; a lift someone drew has none. */
  osm_lift_id?: number
}

/** The pages offer no editing or deleting for lifts imported from map data; a drawn lift is a segment like any other. */
export function isImportedLift(segment: Pick<Segment, 'segment_type' | 'osm_lift_id'>): boolean {
  return segment.segment_type === 'lift' && segment.osm_lift_id != null
}

export interface SegmentEffort {
  id: string
  segment_id: string
  segment_version_id?: string
  version_number?: number
  leaderboard_equivalence_group_id?: string
  activity_id: string
  started_at: string
  elapsed_time_s: number
  is_reverse: boolean
  sport_type: string
  sub_type?: string
  is_indoor?: boolean
  is_virtual?: boolean
  is_electric?: boolean
  /** The place among everyone, in the list of top places only. */
  rank_overall?: number
  is_personal_best: boolean
  /** 1 to 3 among the rider's own times in the ranking. */
  personal_rank?: number
  is_segment_record: boolean
  /** The sport of the ranking the time counts in. */
  leaderboard_sport_type?: string
  /**
   * The rider's fastest time in the ranking, on the efforts of an activity and
   * in the lists of best times. It is missing for a time that counts in no
   * ranking, and an older server never sends it: the ranks of such a row are
   * stored values and are not shown (see `countsInRanking`).
   */
  own_best_time_s?: number
  /** The number of people in the ranking, in the list of top places. */
  participant_count?: number
  /** Missing for a time without a ranking and on a hidden segment. */
  course?: SegmentEffortCourse
  /** A time of an own activity on a segment its rider no longer sees. */
  segment_hidden?: boolean
  segment_name?: string
  segment_type?: string
  segment_type_meta?: Record<string, unknown>
  course_kind?: CourseKind
  control_summary?: CheckpointControlSummary
}

/** Which course of the segment the ranking of a time belongs to. */
export interface SegmentEffortCourse {
  /** Its times compare with the course of today. */
  current: boolean
  /** When its versions were valid, oldest first. Missing if none of them is listed any more. */
  periods?: { from: string | null; until: string | null }[]
  /** The starts of all listed versions of the segment. */
  version_starts?: (string | null)[]
}

/** How a time of an own activity compares with everyone in its ranking. */
export interface SegmentEffortComparison {
  effort_id: string
  /** Set if the time is the entry of its rider and among the first places. */
  place?: number
  participant_count: number
  best_time_s: number
}

/** The value of `sub_type` that stands for activities without a subtype. */
export const NO_SUB_TYPE = 'generic'

/** The value of `gear_id` that stands for activities without equipment. */
export const NO_GEAR = 'none'

/** What there are times for in one direction. */
interface SegmentLeaderboardChoices {
  sub_types: string[]
  electric: boolean
  non_electric: boolean
}

type SegmentLeaderboardDirectionChoices = Partial<Record<'forward' | 'reverse', SegmentLeaderboardChoices>>

export interface SegmentLeaderboardSport {
  sport_type: string
  /** The subtypes of all groups in the order in which to show them. An older server leaves it out. */
  sub_types?: string[]
  groups: {
    leaderboard_group_id: string
    public: { forward: boolean; reverse: boolean }
    own?: { forward: number; reverse: number }
    /** An older server leaves it out. It ignores the filters as well. */
    filters?: { public: SegmentLeaderboardDirectionChoices; own?: SegmentLeaderboardDirectionChoices }
  }[]
}

interface SegmentVersionRemoval {
  changed?: SegmentFieldChange[]
  blocked_reason?: 'from_route'
}

export interface SegmentVersionPeriod {
  course_differs?: boolean
  distance_m?: number
  track_geojson?: string
  id: string
  position: number
  valid_from_at: string | null
  valid_until_at: string | null
  is_current: boolean
  leaderboard_group_id: string
  surface?: string
  sac_scale?: string
  mtb_scale?: string
  difficulty_color?: string
  comparable_with_previous?: boolean
  reversed?: boolean
  note?: string
  removal?: SegmentVersionRemoval
}

export interface SegmentVersions {
  state?: string
  sports: SegmentLeaderboardSport[]
  reference_version_id?: string
  versions: SegmentVersionPeriod[]
}

export interface UpdateSegmentVersionPayload {
  state: string
  valid_from_day?: string
  time_zone?: string
  note?: string | null
  /** answers the 409 that exposing a different course in a privacy zone can return; holds for this request only */
  privacy_zone_confirmed?: boolean
}

export interface DeleteSegmentVersionPayload {
  state: string
  privacy_zone_confirmed?: boolean
}

export interface SegmentPerformance {
  id: string
  activity_id: string
  elapsed_time_s: number
  moving_time_s?: number
  started_at: string
  sport_type: string
  sub_type?: string | null
  leaderboard_sport_type: string
  /** Whether the time was ridden on a course comparable with today's. An older server leaves it out. */
  comparable?: boolean
  title: string
  is_reverse: boolean
  gear_id?: string | null
  gear_name?: string | null
  gear_type?: string | null
  timezone?: string | null
  /** Whether the time counts in rankings. Always sent; an older server leaves it out. */
  ranked?: boolean
  /** Place among the own times of the ranking. Only with a rank, as the best time. */
  own_rank?: number
  own_best_time_s?: number
  /** Start of this pass. One activity can have several. */
  traversal_started_at?: string
  /** Day of the activity where it began, as YYYY-MM-DD */
  day?: string
  is_electric?: boolean
  avg_heart_rate?: number
  avg_power_w?: number
  /** What other recordings of the same pass have. Missing if none of them differs. */
  other_copies?: SegmentPerformanceCopy[]
}

interface SegmentPerformanceCopy {
  sub_type?: string | null
  is_electric?: boolean
  gear_id?: string | null
  gear_name?: string | null
}

export interface SegmentPerformancesResponse {
  performances: SegmentPerformance[]
  count: number
  /** The server applies subtype, e-bike, gear and course. An older server leaves it out and ignores them. */
  filterable?: boolean
}

export interface LeaderboardEntry {
  id: string
  segment_id: string
  segment_version_id?: string
  version_number?: number
  leaderboard_equivalence_group_id?: string
  activity_id: string
  user_id: string
  elapsed_time_s: number
  is_reverse: boolean
  sport_type: string
  rank_overall?: number
  /** People on the leaderboard of this row. An older server leaves it out. */
  participant_count?: number
  is_personal_best: boolean
  is_segment_record: boolean
  started_at: string
  /** The day the activity started, where it started. An older server leaves it out. */
  local_date?: string
  display_name: string
  gear_name?: string
}

export type SegmentLeaderboardQuery = {
  sport_type?: string
  is_reverse?: boolean
  scope?: 'current_version' | 'version' | 'equivalence_group' | 'sport_overall'
  electric_mode?: 'all' | 'exclude_electric' | 'only_electric'
  /** NO_SUB_TYPE for activities without one */
  sub_type?: string
  /** first and last day as YYYY-MM-DD, both included */
  from?: string
  to?: string
  gear_id?: string
  only_mine?: boolean
  version_id?: string
  leaderboard_equivalence_group_id?: string
}

/** Without a scope, the times are ranked on the course of today. */
export type SegmentPerformancesQuery = Pick<
  SegmentLeaderboardQuery,
  'from' | 'to' | 'sub_type' | 'electric_mode' | 'gear_id' | 'scope' | 'leaderboard_equivalence_group_id'
>

export type SegmentVersionRevision = {
  id: string
  segment_id: string
  operation: string
  reason?: string
  affected_from_at?: string
  affected_until_at?: string
  recalculation_run_id?: string
  rollback_of_revision_id?: string
  before_snapshot?: unknown
  after_snapshot?: unknown
  before_snapshot_sha256?: string
  after_snapshot_sha256?: string
  created_at: string
}

export type SegmentVersionRevisionSummary = Omit<
  SegmentVersionRevision,
  'before_snapshot' | 'after_snapshot' | 'before_snapshot_sha256' | 'after_snapshot_sha256'
> & {
  has_snapshots: boolean
}

export type SegmentVersionRevisionsResponse = {
  revisions: SegmentVersionRevisionSummary[]
  limit: number
  offset: number
}

export interface CreateSegmentPayload {
  name: string
  sport_group: string
  segment_type: string
  segment_type_meta?: Record<string, unknown>
  geojson_track: string
  source_activity_id?: string
  description?: string
  terrain_type?: string
  climb_type?: string
  elevation_kind?: 'flat' | 'hilly' | 'uphill' | 'downhill'
  visibility?: SegmentVisibility
  access_scope_id?: string | null
  /** null = legacy match-all inside the stored sport group; [] = none; entries = tuple predicates */
  allowed_predicates?: SportPredicate[] | null
  /** nil on wire = use sport-group default (true for most groups) */
  bidirectional?: boolean
  course_kind?: CourseKind
  controls?: CheckpointControl[]
  /** answers the 409 that showing a segment in a privacy zone returns; holds for this request only */
  privacy_zone_confirmed?: boolean
}

export interface CreateCheckpointCoursePayload {
  name: string
  sport_group: string
  description?: string
  visibility?: SegmentVisibility
  access_scope_id?: string | null
  allowed_predicates?: SportPredicate[] | null
  controls: CheckpointControl[]
  source_activity_id?: string
  /** answers the 409 that showing a segment in a privacy zone returns; holds for this request only */
  privacy_zone_confirmed?: boolean
}

/** Names a segment in answers about something else. */
export interface SegmentRef {
  id: string
  name: string
}

export interface SegmentsResponse {
  segments: Segment[]
  next_cursor?: string
  has_more: boolean
}

export interface FetchSegmentsOpts {
  sport_group?: string
  segment_type?: string
  segment_types?: string
  search?: string
  bbox?: string
  lifts_only_ridden?: boolean
  completed_only?: boolean
  /** segments the viewer has ridden or created; an imported lift does not count as created; completed_only wins */
  ridden_or_own?: boolean
  include_geojson?: boolean
  cursor?: string
  limit?: number
  sac_scale?: string
  mtb_scale?: string
  surface?: string
  elevation_kind?: 'flat' | 'hilly' | 'uphill' | 'downhill'
  /** comma-separated: "public", "private", "shared", or combinations */
  visibility?: string
  /** only own segments that a private zone made private */
  zone_hidden?: boolean
  /** "any" = OR between SAC and MTB; "all" (default) = AND */
  difficulty_match?: 'any' | 'all'
  course_kind?: CourseKind
  course_kinds?: CourseKind[]
  include_control_map_features?: boolean
}

export async function fetchSegments(params: FetchSegmentsOpts = {}): Promise<SegmentsResponse> {
  const qs = new URLSearchParams()
  if (params.sport_group) qs.set('sport_group', params.sport_group)
  if (params.segment_type) qs.set('segment_type', params.segment_type)
  if (params.segment_types) qs.set('segment_types', params.segment_types)
  if (params.search) qs.set('search', params.search)
  if (params.bbox) qs.set('bbox', params.bbox)
  if (params.lifts_only_ridden) qs.set('lifts_only_ridden', 'true')
  if (params.completed_only) qs.set('completed_only', 'true')
  if (params.ridden_or_own) qs.set('ridden_or_own', 'true')
  if (params.include_geojson) qs.set('include_geojson', 'true')
  if (params.cursor) qs.set('cursor', params.cursor)
  if (params.limit !== undefined) qs.set('limit', String(params.limit))
  if (params.sac_scale) qs.set('sac_scale', params.sac_scale)
  if (params.mtb_scale) qs.set('mtb_scale', params.mtb_scale)
  if (params.surface) qs.set('surface', params.surface)
  if (params.elevation_kind) qs.set('elevation_kind', params.elevation_kind)
  if (params.visibility) qs.set('visibility', params.visibility)
  if (params.zone_hidden) qs.set('zone_hidden', 'true')
  if (params.difficulty_match) qs.set('difficulty_match', params.difficulty_match)
  if (params.course_kind) qs.set('course_kind', params.course_kind)
  if (params.course_kinds?.length) qs.set('course_kinds', params.course_kinds.join(','))
  if (params.include_control_map_features) qs.set('include_control_map_features', 'true')

  const q = qs.toString()
  return apiClient<SegmentsResponse>(`/segments${q ? `?${q}` : ''}`)
}

/** correction: the stored values were wrong. changed_since: the new values apply from the chosen calendar day on. */
export type SegmentVersionChange =
  | { kind: 'correction' }
  | {
      kind: 'changed_since'
      valid_from_day: string
      time_zone: string
      comparable: boolean
      note?: string
    }

export interface SegmentFieldChange {
  field: string
  /** way: a detail of the way itself. rules: decides which activities count and how. */
  concerns: 'way' | 'rules'
  /** null = no value; for allowed_predicates no restriction */
  old: unknown
  new: unknown
}

export interface UpdatedSegment extends Segment {
  /** Set when the change makes the server evaluate activities again. */
  recalculation_run_id?: string
}

export interface UpdateSegmentPayload {
  state?: string
  name?: string
  description?: string
  segment_type?: string
  segment_type_meta?: Record<string, unknown>
  /** answers the 409 that a change of the settings can return; changed_since alone adds a version without a changed setting */
  version_change?: SegmentVersionChange
  terrain_type?: string
  climb_type?: string
  elevation_kind?: 'flat' | 'hilly' | 'uphill' | 'downhill'
  visibility?: SegmentVisibility
  access_scope_id?: string | null
  /** absent = unchanged; null = legacy match-all inside the stored sport group; [] = no sports; entries = tuple predicates */
  allowed_predicates?: SportPredicate[] | null
  /** absent = unchanged */
  bidirectional?: boolean
  /** answers the 409 that sharing with more people can return; holds for this request only */
  privacy_zone_confirmed?: boolean
}

export async function fetchSegmentLeaderboard(
  segmentId: string,
  isReverseOrQuery?: boolean | SegmentLeaderboardQuery,
  onlyMine?: boolean,
): Promise<LeaderboardEntry[]> {
  const qs = new URLSearchParams()
  if (typeof isReverseOrQuery === 'object' && isReverseOrQuery !== null) {
    const { only_mine, ...params } = isReverseOrQuery
    for (const [name, value] of Object.entries(params)) {
      if (value !== undefined && value !== '') qs.set(name, String(value))
    }
    if (only_mine) qs.set('only_mine', 'true')
  } else {
    if (isReverseOrQuery !== undefined) qs.set('is_reverse', String(isReverseOrQuery))
    if (onlyMine) qs.set('only_mine', 'true')
  }
  const q = qs.toString()
  return apiClient<LeaderboardEntry[]>(`/segments/${segmentId}/leaderboard${q ? `?${q}` : ''}`)
}

export async function fetchSegment(
  id: string,
  opts: { includeGeoJSON?: boolean; includeControls?: boolean; includeOverlaySummary?: boolean } = {},
): Promise<Segment> {
  const qs = new URLSearchParams()
  if (opts.includeGeoJSON) qs.set('include_geojson', 'true')
  if (opts.includeControls) qs.set('include_controls', 'true')
  if (opts.includeOverlaySummary) qs.set('include_overlay_summary', 'true')
  const query = qs.toString()
  return apiClient<Segment>(`/segments/${id}${query ? `?${query}` : ''}`)
}

export async function fetchSegmentVersions(
  segmentId: string,
  options?: { includeGeometry?: boolean },
): Promise<SegmentVersions> {
  const search = options?.includeGeometry ? '?include=geometry' : ''
  return apiClient<SegmentVersions>(`/segments/${segmentId}/versions${search}`)
}

export async function fetchSegmentPerformances(
  segmentId: string,
  query: SegmentPerformancesQuery = {},
): Promise<SegmentPerformancesResponse> {
  const params = new URLSearchParams()
  for (const [name, value] of Object.entries(query)) {
    if (value) params.set(name, value)
  }
  const search = params.toString()
  return apiClient<SegmentPerformancesResponse>(`/segments/${segmentId}/performances${search ? `?${search}` : ''}`)
}

export async function updateSegment(id: string, payload: UpdateSegmentPayload): Promise<UpdatedSegment> {
  return apiClient<UpdatedSegment>(`/segments/${id}`, { method: 'PUT', body: payload })
}

export function updateSegmentCourse(
  id: string,
  coordinates: [number, number][],
  payload: Pick<UpdateSegmentPayload, 'state' | 'version_change' | 'privacy_zone_confirmed'>,
) {
  return apiClient<UpdatedSegment>(`/segments/${id}/course`, {
    method: 'PUT',
    body: { ...payload, geojson_track: JSON.stringify({ type: 'LineString', coordinates }) },
  })
}

export async function updateSegmentVersion(
  segmentId: string,
  versionId: string,
  payload: UpdateSegmentVersionPayload,
): Promise<UpdatedSegment> {
  return apiClient<UpdatedSegment>(
    `/segments/${encodeURIComponent(segmentId)}/versions/${encodeURIComponent(versionId)}`,
    { method: 'PATCH', body: payload },
  )
}

export async function deleteSegmentVersion(
  segmentId: string,
  versionId: string,
  payload: DeleteSegmentVersionPayload,
): Promise<UpdatedSegment> {
  return apiClient<UpdatedSegment>(
    `/segments/${encodeURIComponent(segmentId)}/versions/${encodeURIComponent(versionId)}`,
    { method: 'DELETE', body: payload },
  )
}

export async function createSegment(payload: CreateSegmentPayload): Promise<Segment> {
  return apiClient<Segment>('/segments', { method: 'POST', body: payload })
}

export async function createCheckpointCourse(payload: CreateCheckpointCoursePayload): Promise<Segment> {
  return createSegment({ ...payload, course_kind: 'checkpoint_sequence', segment_type: 'standard', geojson_track: '' })
}

export async function importCheckpointCourseGeoJSON(payload: unknown): Promise<Segment> {
  return apiClient<Segment>('/segments/import', { method: 'POST', body: payload })
}

export async function deleteSegment(id: string): Promise<void> {
  return apiClient<void>(`/segments/${id}`, { method: 'DELETE' })
}

export async function deleteSegments(ids: string[]): Promise<{ deleted: number }> {
  return apiClient<{ deleted: number }>('/segments', {
    method: 'DELETE',
    body: { ids },
  })
}

export async function fetchActivitySegments(activityId: string): Promise<SegmentEffort[]> {
  return apiClient<SegmentEffort[]>(`/activities/${activityId}/segments`)
}

/**
 * How the times of an own activity compare with everyone. Null where there is
 * no comparison: an older server does not know the request.
 */
export async function fetchActivitySegmentComparison(activityId: string): Promise<SegmentEffortComparison[] | null> {
  try {
    const { efforts } = await apiClient<{ efforts?: SegmentEffortComparison[] }>(
      `/activities/${activityId}/segments/comparison`,
    )
    return Array.isArray(efforts) ? efforts : null
  } catch (error) {
    if (error instanceof ApiError && error.status === 404) return null
    throw error
  }
}

export async function fetchDetectedLaps(activityId: string): Promise<DetectedLap[]> {
  return apiClient<DetectedLap[]>(`/activities/${activityId}/detected-laps`)
}

export interface LapPreviewRequest {
  activity_id: string
  /** The chosen finish. */
  lat: number
  lng: number
  sport_group: string
  allowed_predicates?: SportPredicate[] | null
}

/** Why a finish gives no timed lap. */
export type LapPreviewReason =
  'no_second_pass' | 'not_closed' | 'too_short' | 'sport_not_selected' | 'sport_unsupported'

export interface PreviewLap {
  started_at: string
  elapsed_time_s: number
  distance_m: number
  coordinates: [number, number][] // [lng, lat]
}

export interface LapPreview {
  /** The line to create the lap course from. */
  track_geojson?: string
  /** The length of this line. */
  length_m?: number
  laps: PreviewLap[]
  reason?: LapPreviewReason
}

/** The lap course that starts at a point of an activity, and the laps it would time there. */
export async function previewLapCourse(request: LapPreviewRequest, signal?: AbortSignal): Promise<LapPreview> {
  return apiClient<LapPreview>('/segments/lap-preview', { method: 'POST', body: request, signal })
}

export type SegmentRecalculationRunResponse = {
  status: string
  run_id?: string
  total_activities?: number
}

export async function recomputeSegment(segmentId: string): Promise<SegmentRecalculationRunResponse> {
  return apiClient<SegmentRecalculationRunResponse>(`/segments/${segmentId}/recompute`, {
    method: 'POST',
    body: { operation_id: newUuid() },
  })
}

export type PublishSegmentOptions = {
  privacyZoneConfirmed?: boolean
}

export async function publishSegment(
  id: string,
  options: PublishSegmentOptions = {},
): Promise<SegmentRecalculationRunResponse> {
  const body: { operation_id: string; privacy_zone_confirmed?: boolean } = {
    operation_id: newUuid(),
  }
  if (options.privacyZoneConfirmed) {
    body.privacy_zone_confirmed = true
  }
  return apiClient<SegmentRecalculationRunResponse>(`/segments/${id}/publish`, {
    method: 'POST',
    body,
  })
}

export async function fetchSegmentVersionRevisions(
  segmentId: string,
  opts: { limit?: number; offset?: number } = {},
): Promise<SegmentVersionRevisionsResponse> {
  const qs = new URLSearchParams()
  if (opts.limit !== undefined) qs.set('limit', String(opts.limit))
  if (opts.offset !== undefined) qs.set('offset', String(opts.offset))
  const q = qs.toString()
  return apiClient<SegmentVersionRevisionsResponse>(`/segments/${segmentId}/versions/revisions${q ? `?${q}` : ''}`)
}

export async function fetchSegmentVersionRevision(
  segmentId: string,
  revisionId: string,
): Promise<SegmentVersionRevision> {
  return apiClient<SegmentVersionRevision>(`/segments/${segmentId}/versions/revisions/${revisionId}`)
}

export async function exportSegment(id: string, format: 'gpx' | 'geojson'): Promise<{ blob: Blob; filename?: string }> {
  return apiDownload(`/segments/${id}/export?format=${format}`)
}

export async function exportSegments(
  ids: string[],
  format: 'gpx' | 'geojson',
): Promise<{ blob: Blob; filename?: string }> {
  return apiDownload('/segments/export', { method: 'POST', body: { ids, format } })
}

export interface SegmentPRsResponse {
  efforts: SegmentEffort[]
  count: number
}

export async function fetchSegmentPRs(): Promise<SegmentPRsResponse> {
  return apiClient<SegmentPRsResponse>('/segment-prs')
}

export interface GlobalTopSegmentEffort extends SegmentEffort {
  athlete_count: number
}

export interface GlobalTopSegmentEffortsResponse {
  efforts: GlobalTopSegmentEffort[]
  count: number
}

export async function fetchGlobalTopSegmentPRs(): Promise<GlobalTopSegmentEffortsResponse> {
  return apiClient<GlobalTopSegmentEffortsResponse>('/segment-prs/global-top')
}

// ---- Enrichment (spec §4.7) --------------------------------------------------

export interface SegmentEnrichmentRequest {
  coordinates: Array<[number, number]> // [lng, lat]
  seg_type: 'standard' | 'trail' | 'lap' | 'wintersport' | 'wassersport' | 'lift'
  dominant_sport?: string
}

export interface SurfaceSuggestion {
  dominant: string
  distribution: Record<string, number>
  mixed: boolean
}

export interface ScaleSuggestion {
  dominant: string // e.g. "T3" or "S2"
  max: string // highest scale present
  distribution: Record<string, number>
}

export interface SegmentEnrichmentResponse {
  surface: SurfaceSuggestion | null
  sac_scale: ScaleSuggestion | null
  mtb_scale: ScaleSuggestion | null
  coverage_pct: number // 0..1
  reason?: 'wintersport' | 'wassersport' | 'low_coverage' | 'no_graph' | 'no_data'
}

export async function suggestSegmentEnrichment(req: SegmentEnrichmentRequest): Promise<SegmentEnrichmentResponse> {
  return apiClient<SegmentEnrichmentResponse>('/segments/enrichment-suggest', {
    method: 'POST',
    body: req,
  })
}

// ---- Reverse (spec §4.11) ----------------------------------------------------

export interface ReverseSegmentResponse {
  efforts_updated: number
}

export async function reverseSegment(segmentID: string, state: string): Promise<ReverseSegmentResponse> {
  return apiClient<ReverseSegmentResponse>(`/segments/${encodeURIComponent(segmentID)}/reverse`, {
    method: 'POST',
    body: { state },
  })
}

export interface CoursePass {
  started_at: string
  ended_at: string
  distance_m: number
  reversed: boolean
}

export interface CourseActivity {
  id: string
  title: string
  started_at: string
  timezone: string | null
  sport_type: string
  device: string | null
  passes: CoursePass[]
}

export function fetchCourseActivities(id: string, cursor: string, signal: AbortSignal) {
  return apiClient<{ activities: CourseActivity[]; next: string }>(
    `/segments/${id}/course-activities?cursor=${encodeURIComponent(cursor)}`,
    { signal },
  )
}
