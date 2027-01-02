import type { ActivitySummary, WithoutLifts } from './activitySummary'
import { apiClient, apiDownload, API_BASE } from './client'
import { triggerBlobDownload } from '@/lib/utils'
import type {
  ActivitiesResponse,
  Activity,
  ActivityCounting,
  ActivityGearAssignment,
  StreamPoint,
  Sensor,
  ZoneDistribution,
  PowerCurveResponse,
  Lap,
  Split,
  SplitSummary,
  SwimLength,
  ClimbProEvent,
  ActivitySet,
  ActivityJump,
  ActivityEvent,
  DiveInfo,
  HealthContext,
  DeveloperFieldInfo,
} from './types'

export interface ActivityFilterParams {
  sportTypes?: string[]
  dateFrom?: string
  dateTo?: string
  isIndoor?: boolean | null
  isElectric?: boolean | null
  isVirtual?: boolean | null
  isCommute?: boolean | null
  hasGPS?: boolean | null
  hasLocation?: boolean | null
  gearId?: string
  search?: string
  liftReview?: 'pending'
  valueReview?: 'open'
  includeTags?: string[]
  excludeTags?: string[]
  includeGear?: string[]
  excludeGear?: string[]
  includeDevices?: string[]
  excludeDevices?: string[]
  countryCodes?: string[]
}

export async function fetchActivities(
  cursor?: string,
  limit = 20,
  sortBy?: string,
  sortDir?: string,
  filters?: ActivityFilterParams,
): Promise<ActivitiesResponse> {
  const params = new URLSearchParams({ limit: String(limit) })
  if (cursor) params.set('cursor', cursor)
  if (sortBy) params.set('sort_by', sortBy)
  if (sortDir) params.set('sort_dir', sortDir)

  if (filters?.sportTypes?.length) params.set('sport_type', filters.sportTypes.join(','))
  if (filters?.dateFrom) params.set('date_from', filters.dateFrom)
  if (filters?.dateTo) params.set('date_to', filters.dateTo)
  if (filters?.isIndoor !== null && filters?.isIndoor !== undefined) params.set('is_indoor', String(filters.isIndoor))
  if (filters?.isElectric !== null && filters?.isElectric !== undefined)
    params.set('is_electric', String(filters.isElectric))
  if (filters?.isVirtual !== null && filters?.isVirtual !== undefined)
    params.set('is_virtual', String(filters.isVirtual))
  if (filters?.isCommute !== null && filters?.isCommute !== undefined)
    params.set('is_commute', String(filters.isCommute))
  if (filters?.hasGPS !== null && filters?.hasGPS !== undefined) params.set('has_gps', String(filters.hasGPS))
  if (filters?.hasLocation !== null && filters?.hasLocation !== undefined)
    params.set('has_location', String(filters.hasLocation))
  if (filters?.gearId) params.set('gear_id', filters.gearId)
  if (filters?.search) params.set('search', filters.search)
  if (filters?.liftReview) params.set('lift_review', filters.liftReview)
  if (filters?.valueReview) params.set('value_review', filters.valueReview)
  if (filters?.includeTags?.length) params.set('include_tags', filters.includeTags.join(','))
  if (filters?.excludeTags?.length) params.set('exclude_tags', filters.excludeTags.join(','))
  if (filters?.includeGear?.length) params.set('include_gear', filters.includeGear.join(','))
  if (filters?.excludeGear?.length) params.set('exclude_gear', filters.excludeGear.join(','))
  if (filters?.includeDevices?.length) params.set('include_devices', filters.includeDevices.join(','))
  if (filters?.excludeDevices?.length) params.set('exclude_devices', filters.excludeDevices.join(','))
  if (filters?.countryCodes?.length) params.set('country_codes', filters.countryCodes.join(','))

  return apiClient<ActivitiesResponse>(`/activities?${params}`)
}

/** Longitude, latitude, distance from the start and elevation in metres; the elevation is null if it is unknown. */
export type TourPoint = readonly [lng: number, lat: number, distanceM: number, elevationM: number | null]

export interface LatestTour extends ActivitySummary {
  without_lifts: WithoutLifts
  /** One line per leg of a multisport activity; the distance goes on from one to the next. */
  lines: TourPoint[][]
}

/** Seconds since the start and beats per minute. */
export type PulsePoint = readonly [second: number, heartRate: number]

export interface LatestActivity extends ActivitySummary {
  without_lifts: WithoutLifts
  max_heart_rate?: number
  /** One line per stretch without a gap; null if there are too few values for a curve. */
  pulse: PulsePoint[][] | null
}

/** A tour covered outside or another activity, at most one of them. */
export interface Latest {
  tour: LatestTour | null
  /** Missing from a server that does not know it yet. */
  activity?: LatestActivity | null
}

/** What the dashboard shows at the top. */
export function fetchLatest(): Promise<Latest> {
  return apiClient<Latest>('/activities/latest-tour')
}

function readRecording<T>(path: string, signal?: AbortSignal) {
  return signal ? apiClient<T>(path, { signal }) : apiClient<T>(path)
}

export async function fetchActivity(id: string, signal?: AbortSignal): Promise<Activity> {
  return readRecording<Activity>(`/activities/${id}`, signal)
}

export interface ActivityTrackResponse {
  point_count: number
  coordinates: [number, number][]
}

// Default streams carry effective (corrected) distance, speed and grade.
// `values: 'stored'` returns the values as stored in the file, for editing
// and source-comparison views.
export async function fetchActivityStreams(
  id: string,
  opts?: { values?: 'stored'; signal?: AbortSignal },
): Promise<StreamPoint[]> {
  const query = opts?.values === 'stored' ? '?values=stored' : ''
  return readRecording<StreamPoint[]>(`/activities/${id}/streams${query}`, opts?.signal)
}

export async function fetchActivityTrack(id: string): Promise<ActivityTrackResponse> {
  return apiClient<ActivityTrackResponse>(`/activities/${id}/track`)
}

export async function fetchActivitySensors(id: string): Promise<Sensor[]> {
  return apiClient<Sensor[]>(`/activities/${id}/sensors`)
}

export async function updateActivity(
  id: string,
  data: Partial<
    Pick<
      Activity,
      | 'title'
      | 'description'
      | 'sport_type'
      | 'sub_type'
      | 'tags'
      | 'visibility'
      | 'workout_feel'
      | 'workout_rpe'
      | 'location_lat'
      | 'location_lng'
      | 'is_indoor'
      | 'is_virtual'
      | 'is_electric'
      | 'hide_map'
      | 'data_visibility'
    >
  > & {
    clear_title?: boolean
    clear_description?: boolean
    clear_workout_feel?: boolean
    clear_workout_rpe?: boolean
    counting?: Partial<ActivityCounting>
  },
): Promise<Activity> {
  return apiClient<Activity>(`/activities/${id}`, { method: 'PATCH', body: data })
}

export async function addActivityGearAssignment(
  activityId: string,
  gearId: string,
  roleKey?: string,
): Promise<ActivityGearAssignment> {
  return apiClient<ActivityGearAssignment>(`/activities/${activityId}/gear-assignments`, {
    method: 'POST',
    body: { gear_id: gearId, ...(roleKey ? { role_key: roleKey } : {}) },
  })
}

export async function removeActivityGearAssignment(activityId: string, assignmentId: string): Promise<void> {
  return apiClient<void>(`/activities/${activityId}/gear-assignments/${assignmentId}`, { method: 'DELETE' })
}

/** What a request that recomputes everything left out. */
export interface SkippedScopes {
  /** Scope keys that are not available on this server; missing when nothing was left out. */
  skipped_scopes?: string[]
}

export type ReprocessStart = { job_id: string } & SkippedScopes

/** Recomputes the parts in `scope`; without it, everything the server can serve. */
export async function reprocessActivity(
  id: string,
  scope?: string[],
  smoothWindow?: number,
): Promise<Activity | ReprocessStart> {
  const parts: string[] = []
  if (scope?.length) parts.push(...scope.map(s => `scope=${s}`))
  if (smoothWindow != null) parts.push(`smooth_window=${smoothWindow}`)
  const qs = parts.length ? '?' + parts.join('&') : ''
  return apiClient<Activity | ReprocessStart>(`/activities/${id}/recompute${qs}`, { method: 'POST' })
}

/** Rectangle `[minLon, minLat, maxLon, maxLat]` in degrees (WGS 84); min below max, no antimeridian crossing. */
export type ReprocessBBox = [number, number, number, number]

/**
 * Which activities a recompute covers and what it recomputes; also the
 * params of a scheduled recompute (`activities.recompute`). Without `ids`
 * the other filters combine; with `ids` only `scope` (and `bbox`) apply.
 */
export interface ReprocessFilter {
  sport_types?: string[]
  format?: string
  before?: string
  after?: string
  /** At most 5,000 activity ids. */
  ids?: string[]
  scope?: string[]
  /** Activities whose track (or, without one, start point) lies in one of the boxes; at most 50. */
  bbox?: ReprocessBBox[]
}

/**
 * Answer of a recompute start: `requested` with the schedule that carries
 * the run (it starts as soon as a worker has room), or `already_running`
 * when the user has a recompute waiting or running.
 */
export type RecomputeStartResult =
  { status: 'requested'; schedule_id: string } | { status: 'already_running'; schedule_id?: string; job_id?: string }

/** Starts a recompute of the user's activities as a background run. */
export async function startRecomputeAll(filter?: ReprocessFilter): Promise<RecomputeStartResult> {
  return apiClient<RecomputeStartResult>('/activities/recompute-all', {
    method: 'POST',
    body: filter ?? undefined,
  })
}

/** Progress of the user's latest recompute (or of the run of `schedule_id`). */
export interface RecomputeRunStatus extends SkippedScopes {
  /** `skipped`: the run found nothing to do; its reason is the `message_code` (e.g. `no_matching_scope`). */
  status: 'running' | 'completed' | 'failed' | 'skipped'
  job_id: string
  schedule_id: string | null
  /** Activities recomputed so far. */
  processed: number
  /** Activities whose recompute failed. */
  errors: number
  /** Activities without an original file of which only the stored values were recomputed. */
  partial?: number
  /** How many of these activities skipped each step, by scope key. */
  skipped_stages?: Record<string, number>
  total: number
  started_at: string
  finished_at?: string | null
  /**
   * Message of the run: an i18n key (e.g. `workshopOperations.reprocess.run.tooManyFailures`),
   * an engine code of a run the scheduler ended (`cancelled`, `timeout`, `disk_low`, …),
   * or the reason of a skipped run.
   */
  message_code?: string | null
}

/**
 * A recompute that waits for its run. `wait_reason` is `retry` while a
 * failed attempt waits for its retry at `due_at`, else `queued` (not run yet,
 * requested again, or started again after a server shutdown); `due_at` is
 * when the run became or becomes due. A direct start that waits can be
 * withdrawn by deleting its schedule (`deleteUserTaskSchedule`).
 */
export interface RecomputeWaitingStatus {
  status: 'waiting'
  schedule_id: string
  /** RFC 3339 instant. */
  due_at?: string | null
  wait_reason?: 'queued' | 'retry'
}

/**
 * `idle` without any recompute, `waiting` while a started recompute waits
 * for a worker, else the state of the run.
 */
export type RecomputeStatus = { status: 'idle' } | RecomputeWaitingStatus | RecomputeRunStatus

export async function fetchRecomputeStatus(scheduleId?: string): Promise<RecomputeStatus> {
  const qs = scheduleId ? `?schedule_id=${encodeURIComponent(scheduleId)}` : ''
  return apiClient<RecomputeStatus>(`/activities/recompute-status${qs}`)
}

export type ExportFormat = 'original' | 'gpx' | 'tcx' | 'fit' | 'zip'

/**
 * Returns the full URL for a single-activity export endpoint.
 * The URL includes the /api/v1 prefix so it can be used directly as an
 * <a href> or passed to apiDownload() without double-prefixing.
 */
export function getActivityExportUrl(id: string, format: ExportFormat): string {
  return `${API_BASE}/activities/${id}/export?format=${format}`
}

export async function getZoneDistribution(id: string): Promise<ZoneDistribution> {
  return apiClient<ZoneDistribution>(`/activities/${id}/zone-distribution`)
}

export interface PDCParams {
  period?: 'ytd' | '90d' | 'all'
  from?: string // YYYY-MM-DD
  to?: string // YYYY-MM-DD
  sport_type?: string
}

export async function getPowerCurve(params: PDCParams = {}): Promise<PowerCurveResponse> {
  const searchParams = new URLSearchParams()
  if (params.from && params.to) {
    searchParams.set('from', params.from)
    searchParams.set('to', params.to)
  } else if (params.period) {
    searchParams.set('period', params.period)
  } else {
    searchParams.set('period', 'ytd')
  }
  if (params.sport_type) searchParams.set('sport_type', params.sport_type)
  return apiClient<PowerCurveResponse>(`/stats/power-curve?${searchParams}`)
}

export async function fetchActivityLaps(id: string): Promise<Lap[]> {
  return apiClient<Lap[]>(`/activities/${id}/laps`)
}

export async function fetchActivitySplits(id: string): Promise<{ splits: Split[]; summaries: SplitSummary[] }> {
  return apiClient<{ splits: Split[]; summaries: SplitSummary[] }>(`/activities/${id}/splits`)
}

export async function fetchActivityLengths(id: string): Promise<SwimLength[]> {
  return apiClient<SwimLength[]>(`/activities/${id}/lengths`)
}

export async function fetchActivityClimbPro(id: string): Promise<ClimbProEvent[]> {
  return apiClient<ClimbProEvent[]>(`/activities/${id}/climb-pro`)
}

// ── Non-destructive edit operations ───────────────────────────────────────────

export interface TrimRequest {
  trim_start?: string // RFC3339
  trim_end?: string // RFC3339
}

export async function trimActivity(id: string, req: TrimRequest): Promise<Activity> {
  return apiClient<Activity>(`/activities/${id}/trim`, { method: 'POST', body: req })
}

export interface SplitRequest {
  split_at: string // RFC3339
  // Restore the recorded altitude for the split and apply the elevation model
  // to part 1 again, as one background job (202).
  reapply_elevation_model?: boolean
}

export interface SplitResponse {
  activity_id: string
  new_activity_id: string
}

export interface SplitAcceptedResponse {
  job_id: string
  status: 'started'
  activity_id: string
  new_activity_id: string
  split_at: string
}

// 201 SplitResponse, 200 already_split, 202 SplitAcceptedResponse.
export type SplitResult = SplitResponse | { status: 'already_split' } | SplitAcceptedResponse

export function isSplitAccepted(r: SplitResult): r is SplitAcceptedResponse {
  return 'job_id' in r
}

export function isAlreadySplit(r: SplitResult): r is { status: 'already_split' } {
  return 'status' in r && r.status === 'already_split'
}

export async function splitActivity(id: string, req: SplitRequest): Promise<SplitResult> {
  return apiClient<SplitResult>(`/activities/${id}/split`, { method: 'POST', body: req })
}

// ── Delete ────────────────────────────────────────────────────────────────────

/** What happens to the legs and sources of a deleted activity; without a choice they stay. */
export type DeleteSourcesMode = 'restore' | 'delete'

/** Delete a single activity. */
export async function deleteActivity(id: string, sources?: DeleteSourcesMode): Promise<void> {
  const url = sources ? `/activities/${id}?sources=${sources}` : `/activities/${id}`
  await apiClient<void>(url, { method: 'DELETE' })
}

export interface BulkDeleteResult {
  deleted: number
  cleanup_pending?: boolean
}

/** Bulk-delete multiple activities, reporting any incomplete file cleanup. */
export async function deleteActivities(ids: string[], sources?: DeleteSourcesMode): Promise<BulkDeleteResult> {
  return apiClient<BulkDeleteResult>('/activities', {
    method: 'DELETE',
    body: { ids, sources },
  })
}

// ── Phase 1 Data Endpoints ──────────────────────────────────────────────────────

export async function fetchActivitySets(id: string): Promise<ActivitySet[]> {
  const res = await apiClient<{ sets: ActivitySet[] }>(`/activities/${id}/sets`)
  return res.sets
}

export async function fetchActivityJumps(id: string): Promise<ActivityJump[]> {
  const res = await apiClient<{ jumps: ActivityJump[] }>(`/activities/${id}/jumps`)
  return res.jumps
}

export async function fetchActivityEvents(id: string, limit = 500): Promise<ActivityEvent[]> {
  const res = await apiClient<{ events: ActivityEvent[] }>(`/activities/${id}/events?limit=${limit}`)
  return res.events
}

// ── ZIP Export ────────────────────────────────────────────────────────────────

/**
 * Downloads multiple activities as a ZIP archive.
 * @param ids     Activity IDs to export (empty = all activities of the user)
 * @param format  'original' | 'gpx' | 'tcx' | 'fit'
 * @returns number of activities left out of the ZIP (listed in its missing.txt)
 */
export async function downloadActivitiesZip(ids: string[], format: ExportFormat = 'original'): Promise<number> {
  const { blob, filename, headers } = await apiDownload('/activities/export-zip', {
    method: 'POST',
    body: { ids, format },
  })
  triggerBlobDownload(blob, filename ?? 'skadia-export.zip')
  const skipped = Number.parseInt(headers.get('X-Export-Skipped-Count') ?? '0', 10)
  return Number.isFinite(skipped) && skipped > 0 ? skipped : 0
}

export async function ungroupActivity(id: string): Promise<void> {
  return apiClient<void>(`/activities/${id}/group`, { method: 'DELETE' })
}

/** Legs of a multisport activity in their order. */
export async function fetchChildActivities(activityId: string): Promise<Activity[]> {
  const { children } = await apiClient<{ children: Activity[] | null }>(`/activities/${activityId}/children`)
  return children ?? []
}

export async function fetchDiveInfo(activityId: string): Promise<DiveInfo> {
  return apiClient<DiveInfo>(`/activities/${activityId}/dive`)
}

export async function fetchHealthContext(activityId: string): Promise<HealthContext | null> {
  return apiClient<HealthContext | null>(`/activities/${activityId}/health-context`)
}

export async function fetchDeveloperFields(activityId: string): Promise<DeveloperFieldInfo[]> {
  return apiClient<DeveloperFieldInfo[]>(`/activities/${activityId}/developer-fields`)
}
