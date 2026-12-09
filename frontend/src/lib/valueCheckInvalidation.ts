import type { QueryClient } from '@tanstack/react-query'
import type { ActiveJob } from '@/api/jobs'

// Query invalidation for the value check. Three sets, applied at different
// moments: the decision/transition set when a decision took effect, the
// derived-recompute set when the asynchronous recompute has finished, and the
// split set for both parts of a split.

export interface ValueInvalidationContext {
  /** Recording group of the activity: group candidates read sibling values. */
  groupId?: string | null
  /** The group's activities (siblings included). */
  memberIds?: string[]
  /** Multisport parent: its totals aggregate the children. */
  parentId?: string | null
}

/**
 * Open value review items on the parts hidden under an activity. A decision on
 * a part changes the list of its parent, group primary or merged activity,
 * which the decision's context does not all name, so the whole set is stale.
 */
export const VALUE_REVIEW_OPEN_PARTS_KEY = 'activity-value-check-open-parts'

/** The value-check read and the light status read of one activity. */
export function invalidateValueCheck(qc: QueryClient, id: string): void {
  qc.invalidateQueries({ queryKey: ['activity-value-check', id] })
  qc.invalidateQueries({ queryKey: ['activity-value-check-status', id] })
}

/**
 * After a decision answered 200 and after a transition finished: everything
 * computed from the effective distance, elevation or moving time.
 */
export function invalidateAfterValueDecision(qc: QueryClient, id: string, ctx: ValueInvalidationContext = {}): void {
  // Detail and the readers that apply the effective values to streams, laps,
  // splits, climbs, zones, the track summary and the geo tags.
  for (const key of [
    'activity',
    'activity-streams',
    'activity-laps',
    'activity-splits',
    'activity-climbpro',
    'zone-distribution',
    'activity-track-summary',
    'geo-tags',
    'activity-geo-tags',
  ]) {
    qc.invalidateQueries({ queryKey: [key, id] })
  }
  invalidateValueCheck(qc, id)
  qc.invalidateQueries({ queryKey: [VALUE_REVIEW_OPEN_PARTS_KEY] })

  // Lists show the totals.
  for (const key of ACTIVITY_LIST_QUERY_KEYS) {
    qc.invalidateQueries({ queryKey: [key] })
  }

  if (ctx.groupId) {
    qc.invalidateQueries({ queryKey: ['recording-group', ctx.groupId] })
  }
  // Group candidates read the sibling values, so every member's detail is stale.
  for (const memberId of ctx.memberIds ?? []) {
    if (memberId !== id) qc.invalidateQueries({ queryKey: ['activity', memberId] })
  }

  // Parent totals aggregate the children; the parent page lists the children's totals.
  if (ctx.parentId) {
    qc.invalidateQueries({ queryKey: ['activity', ctx.parentId] })
    qc.invalidateQueries({ queryKey: ['multisport-streams', ctx.parentId] })
    qc.invalidateQueries({ queryKey: ['activity-children', ctx.parentId] })
  }
}

/**
 * After the editor applied or discarded edits: applying the draft records its
 * trim and discarding removes the trims, so the window, the file values of
 * the value check and the effective totals change as after a decision. The
 * track summary of the window changes too.
 */
export function invalidateAfterEditApply(qc: QueryClient, id: string, ctx: ValueInvalidationContext = {}): void {
  invalidateAfterValueDecision(qc, id, ctx)
  qc.invalidateQueries({ queryKey: ['activity-track', id] })
}

/**
 * Activity lists that show the totals: the list page, the calendar (month and
 * year), the dashboard, a device's activities, the fusion queue and group
 * members, the activities of a tag, a summit or a workout.
 */
export const ACTIVITY_LIST_QUERY_KEYS: readonly string[] = [
  'activities',
  'activities-infinite',
  'calendar-activities',
  'activities-year',
  'dashboard-activities',
  'activities-this-week',
  'device-activities',
  'fusion-queue',
  'recording-group-members',
  'summit-activities',
  'tag-activities',
  'workout',
]

/**
 * Cross-activity aggregates computed from the effective totals of many
 * activities. Prefix matching reaches only keys that start with the same root,
 * so each reader root is named (`gear-detail` is not under `gear`). The guard
 * `queryKeys.valueInvalidation.guard.test.ts` requires every query-key root
 * to be classified.
 */
export const CROSS_ACTIVITY_QUERY_KEYS: readonly string[] = [
  'analytics',
  'gear',
  'gear-detail',
  'gear-costs',
  'maintenance-alerts',
  'lifetime-stats',
  'eddington',
  'distributions',
  'pmc',
  'calendar-pmc',
  'yearly-overview',
  'sport-type-stats',
  'streaks',
  'personal-records',
  'pr-history',
  'segment-performances',
  'segment-prs',
  'segment-prs-global-top',
  'segment-leaderboard',
]

/**
 * When `recompute_pending` turns false: the readers fed by the asynchronous
 * derived recompute (best efforts, segments, climbs, stops, intervals, laps)
 * and the cross-activity aggregates.
 *
 * Deliberately omitted: `power-curve` (power is not a governed value),
 * `activity-sensors` and `activity-photos` (unaffected by the governed values).
 */
export function invalidateAfterDerivedRecompute(qc: QueryClient, id: string): void {
  for (const key of [
    'activity-best-efforts',
    'activity-segments',
    'activity-climbs',
    'activity-stops',
    'activity-intervals',
    'detected-laps',
  ]) {
    qc.invalidateQueries({ queryKey: [key, id] })
  }
  for (const key of CROSS_ACTIVITY_QUERY_KEYS) {
    qc.invalidateQueries({ queryKey: [key] })
  }
}

/** After a split: both parts, the track (the split changes its extent) and the group. */
export function invalidateAfterSplit(
  qc: QueryClient,
  id: string,
  newId: string,
  ctx: ValueInvalidationContext = {},
): void {
  for (const part of [id, newId]) {
    invalidateAfterValueDecision(qc, part, ctx)
    invalidateAfterDerivedRecompute(qc, part)
    qc.invalidateQueries({ queryKey: ['activity-track', part] })
  }
  if (ctx.groupId) {
    qc.invalidateQueries({ queryKey: ['recording-group', ctx.groupId] })
  }
}

// ── Account-wide invalidation after runs over many activities ──────────────

/**
 * Minimum gap between two account-wide invalidations triggered by
 * `stream_recompute` completions: a run over many activities completes one
 * per changed activity, and refetching every list each time would flood the
 * API while the run is still going.
 */
export const ACCOUNT_WIDE_INVALIDATION_GAP_MS = 30_000

let lastAccountWideInvalidation = Number.NEGATIVE_INFINITY
// One deferred invalidation at the end of the gap for completions that fell
// inside it, so the last change of a burst is never lost.
let trailingInvalidation: ReturnType<typeof setTimeout> | null = null
let trailingClient: QueryClient | null = null

function cancelTrailingInvalidation(): void {
  if (trailingInvalidation !== null) clearTimeout(trailingInvalidation)
  trailingInvalidation = null
  trailingClient = null
}

/** Test hook: forget the last account-wide invalidation and drop a deferred one. */
export function resetAccountWideInvalidationThrottle(): void {
  lastAccountWideInvalidation = Number.NEGATIVE_INFINITY
  cancelTrailingInvalidation()
}

/**
 * After a real value re-check or bulk run ended (completed, cancelled or failed:
 * a run commits item by item, so the items written before it stopped changed):
 * any activity of the account may have new totals or a new review state, so
 * every detail, value-check read, list and cross-activity aggregate is stale.
 * Dry runs write nothing and never call this.
 */
export function invalidateAfterValueRun(qc: QueryClient): void {
  lastAccountWideInvalidation = Date.now()
  // This one covers whatever a deferred invalidation was waiting for.
  cancelTrailingInvalidation()
  for (const key of [
    'activity',
    'activity-value-check',
    'activity-value-check-status',
    VALUE_REVIEW_OPEN_PARTS_KEY,
    'activity-children',
    ...ACTIVITY_LIST_QUERY_KEYS,
    ...CROSS_ACTIVITY_QUERY_KEYS,
  ]) {
    qc.invalidateQueries({ queryKey: [key] })
  }
}

/** Phase of a value re-check job that is a dry run (preview). */
export const VALUE_CHECK_PREVIEW_PHASE = 'value_check_preview'

const VALUE_RUN_JOB_TYPES: ReadonlySet<string> = new Set(['value_check', 'value_bulk'])

/** A real (not dry-run) value re-check or bulk job. */
function isRealValueRun(job: ActiveJob): boolean {
  return VALUE_RUN_JOB_TYPES.has(job.job_type) && job.phase !== VALUE_CHECK_PREVIEW_PHASE
}

/** A value re-check (dry or real) as listed in the active jobs. */
export function isValueCheckJob(job: ActiveJob): boolean {
  return job.job_type === 'value_check'
}

/**
 * Invalidation for a value-related job that just finished in the active-jobs
 * list, with `jobs` the same list. Returns false when the job type is not
 * value-related (the caller handles it).
 *
 * - A real value run that ended, however it ended: account-wide.
 * - A dry run: nothing, it wrote nothing.
 * - A derived recompute (`stream_recompute`): account-wide only when no real
 *   value run of the user is still going (its end invalidates anyway); at most
 *   once per gap, a completion inside the gap is caught up once at its end.
 */
export function invalidateForFinishedValueJob(qc: QueryClient, job: ActiveJob, jobs: readonly ActiveJob[]): boolean {
  if (VALUE_RUN_JOB_TYPES.has(job.job_type)) {
    if (isRealValueRun(job) && (job.status === 'completed' || job.status === 'cancelled' || job.status === 'failed')) {
      invalidateAfterValueRun(qc)
    }
    return true
  }
  if (job.job_type === 'stream_recompute') {
    if (job.status !== 'completed') return true
    // A running dry run invalidates nothing when it ends, so it does not hold this back.
    const valueRunGoing = jobs.some(j => j.status === 'running' && isRealValueRun(j))
    if (valueRunGoing) return true
    const wait = lastAccountWideInvalidation + ACCOUNT_WIDE_INVALIDATION_GAP_MS - Date.now()
    if (wait > 0) {
      trailingClient = qc
      if (trailingInvalidation === null) {
        trailingInvalidation = setTimeout(() => {
          const client = trailingClient
          trailingInvalidation = null
          trailingClient = null
          if (client) invalidateAfterValueRun(client)
        }, wait)
      }
      return true
    }
    invalidateAfterValueRun(qc)
    return true
  }
  return false
}
