import type { QueryClient } from '@tanstack/react-query'
import type { ActiveJob } from '@/api/jobs'
import { createInvalidationThrottle } from '@/lib/invalidationThrottle'
import {
  VALUE_CHECK_ROOT,
  VALUE_CHECK_STATUS_ROOT,
  VALUE_REVIEW_OPEN_PARTS_KEY,
  valueCheckQueryKey,
  valueCheckStatusQueryKey,
} from '@/lib/valueCheckQueryKeys'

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
 * Readers of one activity (`[root, id, …]`) that apply the effective values to
 * streams, laps, splits, climbs, zones, the track summary and the geo tags.
 */
const EFFECTIVE_VALUE_READER_KEYS: readonly string[] = [
  'activity-streams',
  'activity-laps',
  'activity-splits',
  'activity-climbpro',
  'zone-distribution',
  'activity-track-summary',
  'geo-tags',
  'activity-geo-tags',
]

/** Readers of one activity fed by the asynchronous derived recompute. */
const DERIVED_READER_KEYS: readonly string[] = [
  'activity-best-efforts',
  'activity-segments',
  'activity-climbs',
  'activity-stops',
  'activity-intervals',
  'detected-laps',
]

/**
 * Per-activity readers that a run over many activities may leave stale, reached
 * by root so that only mounted queries refetch and cached ones of other
 * activities are marked stale. The parent's streams and the recording group
 * read the values of other activities. Not included: `activity-track` (geometry,
 * only a trim changes it).
 */
const PER_ACTIVITY_READER_KEYS: readonly string[] = [
  ...EFFECTIVE_VALUE_READER_KEYS,
  ...DERIVED_READER_KEYS,
  'multisport-streams',
  'recording-group',
]

/**
 * The editor's file values (`[…, id, 'stored']`) are the stored rows, which no
 * value run changes; refetching them would only reload the stream of an open
 * editor.
 */
const isNotStoredStreams = (query: { queryKey: readonly unknown[] }): boolean => query.queryKey[2] !== 'stored'

/** The value-check read and the light status read of one activity. */
export function invalidateValueCheck(qc: QueryClient, id: string): void {
  qc.invalidateQueries({ queryKey: valueCheckQueryKey(id) })
  qc.invalidateQueries({ queryKey: valueCheckStatusQueryKey(id) })
}

/**
 * After a decision answered 200 and after a transition finished: everything
 * computed from the effective distance, elevation or moving time.
 */
export function invalidateAfterValueDecision(qc: QueryClient, id: string, ctx: ValueInvalidationContext = {}): void {
  // Detail and the readers that apply the effective values to streams, laps,
  // splits, climbs, zones, the track summary and the geo tags.
  for (const key of ['activity', ...EFFECTIVE_VALUE_READER_KEYS]) {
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
  'device-activities',
  'fusion-queue',
  'recording-group-members',
  'summit-activities',
  'tag-activities',
  'workout',
]

/** Ranks and times on segments. */
const SEGMENT_RANK_QUERY_KEYS: readonly string[] = [
  'segment-performances',
  'segment-prs',
  'segment-prs-global-top',
  'segment-leaderboard',
  'segment-versions',
]

/** Everything that shows ranks, times or counts of segments. */
export const SEGMENT_RESULT_QUERY_KEYS: readonly string[] = [
  ...SEGMENT_RANK_QUERY_KEYS,
  'activity-segments',
  'segment',
  'segments',
  'segments-overlay-list',
  'map-segments',
]

function invalidateSegmentQueries(qc: QueryClient, keys: readonly string[]): void {
  for (const key of keys) {
    const filters = { queryKey: [key] }
    if (qc.isFetching(filters) === 0) {
      qc.invalidateQueries(filters)
      continue
    }
    // The answer of a load that is still running may have been read before the
    // change, and would count as fresh.
    void qc.cancelQueries(filters).then(() => qc.invalidateQueries(filters))
  }
}

/** Marks every cached segment detail, list, map, rank and time query stale. */
export function invalidateSegmentResults(qc: QueryClient): void {
  invalidateSegmentQueries(qc, SEGMENT_RESULT_QUERY_KEYS)
}

/** The lists of times on segments name the equipment and can be filtered by it. */
export function invalidateSegmentGearResults(qc: QueryClient): void {
  invalidateSegmentQueries(qc, ['segment-leaderboard', 'segment-performances'])
}

/** An e-bike tag assignment can change the available sport-filtered segment results. */
export function invalidateSegmentTagResults(qc: QueryClient): void {
  invalidateSegmentQueries(qc, ['segment-leaderboard', 'segment-versions', 'segment-performances'])
}

/**
 * Cross-activity aggregates computed from the effective totals of many
 * activities. Prefix matching reaches only keys that start with the same root,
 * so each reader root is named (`gear-detail` is not under `gear`). The guard
 * `queryKeys.valueInvalidation.guard.test.ts` requires every query-key root
 * to be classified.
 */
export const CROSS_ACTIVITY_QUERY_KEYS: readonly string[] = [
  'analytics',
  'rule-preview',
  'gear',
  'gear-detail',
  'gear-costs',
  'maintenance-alerts',
  'workshop',
  'lifetime-stats',
  'eddington',
  'distributions',
  'calendar-pmc',
  'yearly-overview',
  'sport-type-stats',
  'streaks',
  'personal-records',
  'pr-history',
  ...SEGMENT_RANK_QUERY_KEYS,
]

/**
 * When `recompute_pending` turns false: the detail with the computed training
 * load, the readers fed by the asynchronous derived recompute (best efforts,
 * segments, climbs, stops, intervals, laps) and the cross-activity aggregates.
 *
 * Deliberately omitted: `power-curve` (power is not a governed value),
 * `activity-sensors` and `activity-photos` (unaffected by the governed values).
 */
export function invalidateAfterDerivedRecompute(qc: QueryClient, id: string): void {
  for (const key of ['activity', ...DERIVED_READER_KEYS]) {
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

function invalidateValueReaders(qc: QueryClient): void {
  for (const key of [
    'activity',
    VALUE_CHECK_ROOT,
    VALUE_CHECK_STATUS_ROOT,
    VALUE_REVIEW_OPEN_PARTS_KEY,
    'activity-children',
    ...ACTIVITY_LIST_QUERY_KEYS,
    ...CROSS_ACTIVITY_QUERY_KEYS,
  ]) {
    qc.invalidateQueries({ queryKey: [key] })
  }
  for (const key of PER_ACTIVITY_READER_KEYS) {
    qc.invalidateQueries({ queryKey: [key], predicate: isNotStoredStreams })
  }
}

const accountWideInvalidation = createInvalidationThrottle(invalidateValueReaders)

/** Test hook: forget the last account-wide invalidation and drop a deferred one. */
export const resetAccountWideInvalidationThrottle = accountWideInvalidation.reset

/**
 * After a real value re-check or bulk run ended (completed, cancelled or failed:
 * a run commits item by item, so the items written before it stopped changed):
 * any activity of the account may have new totals or a new review state, so
 * every detail, per-activity reader, value-check read, list and cross-activity
 * aggregate is stale.
 * Dry runs write nothing and never call this.
 */
export function invalidateAfterValueRun(qc: QueryClient): void {
  accountWideInvalidation.now(qc)
}

/** Phase of a value re-check job that is a dry run (preview). */
export const VALUE_CHECK_PREVIEW_PHASE = 'value_check_preview'

/** Runs that commit new totals or results activity by activity. */
const DERIVED_RUN_JOB_TYPES: ReadonlySet<string> = new Set([
  'stream_recompute',
  'recompute_all_tss',
  'activity_sport_changes',
  'recording_group_sports',
])

const VALUE_RUN_JOB_TYPES: ReadonlySet<string> = new Set(['value_check', 'value_bulk'])

/** A real (not dry-run) value re-check or bulk job. */
function isRealValueRun(job: ActiveJob): boolean {
  return VALUE_RUN_JOB_TYPES.has(job.job_type) && job.phase !== VALUE_CHECK_PREVIEW_PHASE
}

/**
 * Invalidation for a value-related job that just finished in the active-jobs
 * list, with `jobs` the same list. Returns false when the job type is not
 * value-related (the caller handles it).
 *
 * - A real value run that ended, however it ended: account-wide.
 * - A dry run: nothing, it wrote nothing.
 * - A derived recompute (`stream_recompute`), the recalculation of the
 *   training load of all activities, the refresh after a sport change and the
 *   comparison of sports in recording groups: account-wide only when no real value run of the user is still going (its
 *   end invalidates anyway); at most once per gap, a completion inside the gap
 *   is caught up once at its end.
 */
export function invalidateForFinishedValueJob(qc: QueryClient, job: ActiveJob, jobs: readonly ActiveJob[]): boolean {
  if (VALUE_RUN_JOB_TYPES.has(job.job_type)) {
    if (isRealValueRun(job) && (job.status === 'completed' || job.status === 'cancelled' || job.status === 'failed')) {
      invalidateAfterValueRun(qc)
    }
    return true
  }
  if (DERIVED_RUN_JOB_TYPES.has(job.job_type)) {
    // A run commits row by row: a failed one may have changed activities too.
    if (job.status !== 'completed' && job.status !== 'failed') return true
    // A running dry run invalidates nothing when it ends, so it does not hold this back.
    const valueRunGoing = jobs.some(j => j.status === 'running' && isRealValueRun(j))
    if (valueRunGoing) return true
    accountWideInvalidation.request(qc)
    return true
  }
  return false
}
