import { ApiError, apiClient } from './client'
import type { ActiveJob } from './jobs'
import type { Activity } from './types'

export type ValueSource = 'file' | 'gps' | 'recording' | 'dem' | 'group'
export type ValueMetricName = 'distance' | 'elevation' | 'moving_time'
export type ValueOrigin = 'auto' | 'user' | 'device_rule'
export type ValueVerdict = 'impossible' | 'impossible_unverified' | 'notable' | 'plausible' | 'unknown'
export type QualityTier = 'good' | 'fair' | 'poor'
export type ValuePolicy = 'strict' | 'trust'
export type MovingMethod = 'displacement' | 'device_speed'

export const VALUE_METRICS: readonly ValueMetricName[] = ['distance', 'elevation', 'moving_time']

export interface ValueQuality {
  tier: QualityTier
  reasons?: string[]
}

export interface ValueCandidate {
  source: ValueSource
  source_activity_id?: string
  value: number
  loss_value?: number
  method?: MovingMethod
  quality: ValueQuality
}

export interface ValueEligibility {
  status: 'checked' | 'hint_only' | 'unknown'
  reason?: string
}

export interface ValueTransitionSplit {
  split_at: string
  new_activity_id: string
  done: boolean
}

export interface ValueTransition {
  target_source: ValueSource | null
  clear: boolean
  state: 'pending' | 'failed'
  failed_code: string | null
  requested_at: string
  split?: ValueTransitionSplit
}

export interface DEMAvailability {
  available: boolean
  applied: boolean
  reason?: string
  coverage_pct?: number
}

export interface ValueSuggestion {
  source: ValueSource
  source_activity_id?: string
}

/**
 * Finding of the value check on an activity that has no stored assessment yet
 * (not checked so far): computed on read, nothing is stored until the user
 * decides or the activity is checked. Open review entries and the list filter
 * do not count it.
 */
export interface ValuePreliminary {
  verdict: Extract<ValueVerdict, 'impossible' | 'impossible_unverified' | 'notable'>
  reason_code: string
  reason_params?: Record<string, number>
  suggested: ValueSuggestion | null
}

export interface ValueDecision {
  source: ValueSource
  origin: ValueOrigin
  source_activity_id?: string
  rule_device_id?: string
}

export interface ValueMetricState {
  effective_source: ValueSource
  effective_value: number | null
  effective_loss_value?: number | null
  file_value: number | null
  file_loss_value?: number | null
  file_origin: string | null
  eligibility?: ValueEligibility
  candidates: ValueCandidate[]
  suggested: ValueSuggestion | null
  verdict: ValueVerdict | null
  reason_code: string | null
  reason_params?: Record<string, number>
  /** Optional: older responses carry no preliminary assessment. */
  preliminary?: ValuePreliminary | null
  decision: ValueDecision | null
  fallback: boolean
  review_state: string | null
  acknowledged_at: string | null
  version: number
  transition: ValueTransition | null
  split_pending: boolean
  dem_availability?: DEMAvailability
}

export interface ValueCheck {
  stale: boolean
  derived_fields: string[]
  recompute_pending: boolean
  algorithm_version: number
  distance: ValueMetricState
  elevation: ValueMetricState
  moving_time: ValueMetricState
}

export interface ValueMetricStatus {
  version: number
  transition: ValueTransition | null
  /** Optional: the status read does not report the preliminary assessment (see `valueCheckFingerprint`). */
  preliminary?: ValuePreliminary | null
}

export interface ValueCheckStatus {
  recompute_pending: boolean
  /** Null for an activity without a value check (a multisport parent). */
  metrics: Record<ValueMetricName, ValueMetricStatus> | null
}

/** How a part hides under the activity it is listed with. */
export type ValueReviewPartKind = 'multisport_child' | 'group_secondary' | 'group_secondary_child' | 'fusion_source'

/**
 * A hidden part of an activity (multisport part, another device's recording of
 * the recording group or a multisport part of it, source of a merged activity)
 * with open value review items; its value check is on its own page.
 */
export interface ValueReviewOpenPart {
  activity_id: string
  kind: ValueReviewPartKind
  display_title: string | null
  sport_type: string
  sub_type: string | null
  started_at: string
  /** Metrics with an open item, sorted. */
  metrics: ValueMetricName[]
}

export interface ValueMetricCounts {
  auto: number
  device_rule: number
  hints: number
  new_hints: number
  removals: number
}

export interface ValueCheckJobCounts {
  dry_run: boolean
  processed: number
  changed: number
  errors: number
  activities: ValueMetricCounts
  metrics?: Record<ValueMetricName, ValueMetricCounts>
}

export type ValueBulkAction = 'acknowledge' | 'apply_suggested' | 'ignore' | 'revert_auto'

export interface ValueBulkJobCounts {
  action: ValueBulkAction
  processed: number
  changed: number
  queued: number
  skipped: number
  errors: number
}

export type ValueCheckJobOrigin = 'workshop' | 'device_rule'

export interface ValueCheckRunFilter {
  sport_types?: string[]
  format?: string
  after?: string
  before?: string
}

export type ValueCheckJobSelection =
  | { kind: 'ids'; activities: number }
  | { kind: 'filter'; filter: ValueCheckRunFilter }
  | { kind: 'all' }

export interface ValueJob {
  id: string
  job_type: string
  status: string
  progress_current: number
  progress_total: number
  error: string | null
  dry_run?: boolean
  origin?: ValueCheckJobOrigin
  selection?: ValueCheckJobSelection
  device_id?: string
  /** value_bulk only: the decision the job applies. */
  action?: ValueBulkAction
  cancel_requested?: boolean
  value_check?: ValueCheckJobCounts
  value_bulk?: ValueBulkJobCounts
}

export interface DeviceValueRule {
  metric: ValueMetricName
  policy: ValuePolicy
  firmware: string | null
  created_at: string
  updated_at: string
}

export interface ValueJobStarted {
  job_id: string
  status: 'started'
}

export interface ValueBulkRequest {
  action: ValueBulkAction
  activity_ids?: string[]
  metrics?: ValueMetricName[]
}

/** Most activity ids one re-check or bulk request may name (the server refuses more). */
export const MAX_VALUE_RUN_ACTIVITY_IDS = 5000

// An empty job_id with zero activities means nothing matched and no job started.
// Select by ids or by filter, never both; `from_job` (real run only) confirms a
// finished Workshop preview and takes its selection.
export interface ValueCheckRunRequest {
  dry_run: boolean
  activity_ids?: string[]
  filter?: ValueCheckRunFilter
  from_job?: string
}

export interface ValueJobAccepted {
  job_id: string
  activities: number
}

// Only for seeding the value-check query from a detail response: Activity
// itself carries no value_check because detail-cache writers replace the
// object with bodies that lack it.
export type ActivityDetail = Activity & { value_check?: ValueCheck | null }

export function isValueJobStarted(x: ValueCheck | ValueJobStarted): x is ValueJobStarted {
  return 'job_id' in x
}

const TERMINAL_JOB_STATUSES: ReadonlySet<string> = new Set([
  'completed',
  'completed_with_errors',
  'failed',
  'cancelled',
])

export function isTerminalJobStatus(status: string): boolean {
  return TERMINAL_JOB_STATUSES.has(status)
}

/** Machine code of a problem response: `code` (problem+json), else `error_code`. */
export function valueErrorCode(err: unknown): string | null {
  if (!(err instanceof ApiError)) return null
  const code = err.json?.code ?? err.json?.error_code
  return typeof code === 'string' ? code : null
}

/** Id of the job a 409 (another value job holds the user's slot) names, if it names one. */
export function conflictingValueJobId(err: ApiError): string | null {
  const id = err.json?.job_id
  return typeof id === 'string' && id !== '' ? id : null
}

const decisionPath = (id: string, metric: ValueMetricName) => `/activities/${id}/value-decisions/${metric}`

// The explicit If-Match (the metric's version) wins over any cached ETag, which
// goes stale after background transitions.
const ifMatch = (version: number) => ({ 'If-Match': String(version) })

export async function fetchValueCheck(id: string): Promise<ValueCheck | null> {
  const res = await apiClient<{ value_check: ValueCheck | null }>(`/activities/${id}/value-check`)
  return res.value_check
}

export function fetchValueCheckStatus(id: string): Promise<ValueCheckStatus> {
  return apiClient<ValueCheckStatus>(`/activities/${id}/value-check/status`)
}

export async function fetchValueReviewOpenParts(id: string): Promise<ValueReviewOpenPart[]> {
  const res = await apiClient<{ open_parts: ValueReviewOpenPart[] }>(`/activities/${id}/value-check/open-parts`)
  return res.open_parts
}

export function putValueDecision(
  id: string,
  metric: ValueMetricName,
  body: { source: ValueSource; source_activity_id?: string },
  version: number,
): Promise<ValueCheck | ValueJobStarted> {
  return apiClient<ValueCheck | ValueJobStarted>(decisionPath(id, metric), {
    method: 'PUT',
    body,
    headers: ifMatch(version),
  })
}

export function deleteValueDecision(
  id: string,
  metric: ValueMetricName,
  version: number,
): Promise<ValueCheck | ValueJobStarted> {
  return apiClient<ValueCheck | ValueJobStarted>(decisionPath(id, metric), {
    method: 'DELETE',
    headers: ifMatch(version),
  })
}

export function acknowledgeValueDecision(id: string, metric: ValueMetricName, version: number): Promise<ValueCheck> {
  return apiClient<ValueCheck>(`${decisionPath(id, metric)}/acknowledge`, {
    method: 'POST',
    headers: ifMatch(version),
  })
}

/**
 * Takes back the metric's automatic correction: the imported value applies
 * again and the finding stays open as a hint (apply or ignore it later); the
 * check makes no new automatic correction for it. 422 nothing_to_revert
 * without an automatic correction. An imported distance that is not stored
 * is restored by a job (202).
 */
export function revertValueDecision(
  id: string,
  metric: ValueMetricName,
  version: number,
): Promise<ValueCheck | ValueJobStarted> {
  return apiClient<ValueCheck | ValueJobStarted>(`${decisionPath(id, metric)}/revert`, {
    method: 'POST',
    headers: ifMatch(version),
  })
}

/**
 * Removes the metric's failed value change and nothing else: the decision,
 * its origin and the totals stay. 409 value_transition_pending while the
 * change has not failed yet.
 */
export function dismissValueTransition(id: string, metric: ValueMetricName, version: number): Promise<ValueCheck> {
  return apiClient<ValueCheck>(`${decisionPath(id, metric)}/transition`, {
    method: 'DELETE',
    headers: ifMatch(version),
  })
}

export function bulkValueDecisions(body: ValueBulkRequest): Promise<ValueJobAccepted> {
  return apiClient<ValueJobAccepted>('/activities/value-decisions/bulk', { method: 'POST', body })
}

export function startValueCheckRun(body: ValueCheckRunRequest): Promise<ValueJobAccepted> {
  return apiClient<ValueJobAccepted>('/activities/value-check', { method: 'POST', body })
}

export function cancelValueJob(id: string): Promise<ValueJob> {
  return apiClient<ValueJob>(`/value-jobs/${id}/cancel`, { method: 'POST' })
}

/** Problem code of a 429 from the per-user limits on the value routes. */
export const VALUE_RATE_LIMITED_CODE = 'rate_limited'

/** i18n key of the message for a refused-by-rate-limit request. */
export const VALUE_RATE_LIMITED_KEY = 'valueCheck.errors.rateLimited'

/** i18n key of the Workshop re-check message for a start/cancel problem code, or null if unmapped. */
export function valueCheckRunErrorKey(code: string | null): string | null {
  switch (code) {
    case VALUE_RATE_LIMITED_CODE:
      return VALUE_RATE_LIMITED_KEY
    case 'invalid_value_check_selection':
      return 'valueCheck.workshop.invalidSelection'
    case 'value_job_not_running':
      return 'valueCheck.workshop.notRunning'
    default:
      return null
  }
}

export function fetchValueJob(id: string): Promise<ValueJob> {
  return apiClient<ValueJob>(`/value-jobs/${id}`)
}

/**
 * The job of `jobType` in `jobs` (an active-jobs list) that is still running
 * when read, or null (none listed, ended meanwhile, or the read failed: the
 * job indicator still shows it).
 */
async function findRunningJob(jobs: readonly ActiveJob[], jobType: string): Promise<ValueJob | null> {
  const listed = jobs.find(j => j.job_type === jobType && j.status === 'running')
  if (!listed) return null
  try {
    const found = await fetchValueJob(listed.id)
    return found.status === 'running' ? found : null
  } catch {
    return null
  }
}

/** The running value re-check (`value_check`) of an active-jobs list, once read. */
export const findRunningValueCheckJob = (jobs: readonly ActiveJob[]) => findRunningJob(jobs, 'value_check')

/** The running bulk decision job (`value_bulk`) of an active-jobs list, once read. */
export const findRunningValueBulkJob = (jobs: readonly ActiveJob[]) => findRunningJob(jobs, 'value_bulk')

export async function listDeviceValueRules(deviceId: string): Promise<DeviceValueRule[]> {
  const res = await apiClient<{ rules: DeviceValueRule[] }>(`/hardware/${deviceId}/value-rules`)
  return res.rules
}

export function putDeviceValueRule(
  deviceId: string,
  metric: ValueMetricName,
  policy: ValuePolicy,
): Promise<DeviceValueRule> {
  return apiClient<DeviceValueRule>(`/hardware/${deviceId}/value-rules/${metric}`, {
    method: 'PUT',
    body: { policy },
  })
}

export async function deleteDeviceValueRule(deviceId: string, metric: ValueMetricName): Promise<void> {
  await apiClient<null>(`/hardware/${deviceId}/value-rules/${metric}`, { method: 'DELETE' })
}

export function applyDeviceValueRules(deviceId: string, dryRun: boolean): Promise<ValueJobAccepted> {
  return apiClient<ValueJobAccepted>(`/hardware/${deviceId}/value-rules/apply`, {
    method: 'POST',
    body: { dry_run: dryRun },
  })
}
