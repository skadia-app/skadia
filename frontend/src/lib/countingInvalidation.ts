import type { QueryClient } from '@tanstack/react-query'
import type { Activity } from '@/api/types'
import { createInvalidationThrottle } from '@/lib/invalidationThrottle'
import { invalidateGearReads } from '@/lib/queryKeys'
import {
  ACTIVITY_LIST_QUERY_KEYS,
  CROSS_ACTIVITY_QUERY_KEYS,
  invalidateSegmentResults,
  SEGMENT_RESULT_QUERY_KEYS,
} from '@/lib/valueCheckInvalidation'

/**
 * Everything that counts activities: lists, statistics, records, summits,
 * tiles, tags, devices and workouts. Segment results are added by
 * `invalidateSegmentResults`, gear by `invalidateGearReads`. Which activities count changes when one is entered by
 * hand, excluded, deleted, grouped, merged or made the primary recording of its
 * group.
 */
const COUNTED_ACTIVITY_KEYS: readonly string[] = [
  ...ACTIVITY_LIST_QUERY_KEYS,
  ...CROSS_ACTIVITY_QUERY_KEYS.filter(key => !SEGMENT_RESULT_QUERY_KEYS.includes(key)),
  'recording-group',
  'recording-groups',
  'recording-groups-badge',
  'power-curve',
  'running-form',
  'running-form-baseline',
  'activity-best-efforts',
  'best-effort-exclusions',
  'terra-incognita',
  'visited-pois',
  'summit-collection',
  'summit-collection-all',
  'summit-tile-version',
  'tags',
  'tag-delete-impact',
  'tag-merge-preview',
  'device',
  'devices',
  'devices-all',
  'devices-recorders',
  'workouts',
  'component-service-intervals',
  'service-intervals',
  'geodata-suggestions',
  // Lists that a deleted activity or its photos must leave.
  'activities-search',
  'activities-for-reprocess',
  'unlocated-activities',
  'map-photos',
  'photo-feed',
  'photo-search',
]

/**
 * After a change of what counts. Call it when the change is saved: results
 * computed on read are new at once. The stored ones (training load, segment
 * ranks, gear totals) follow with the `counting_refresh` job, whose end
 * invalidates the same list again.
 */
export function invalidateAfterCountingChange(qc: QueryClient): void {
  for (const key of COUNTED_ACTIVITY_KEYS) {
    qc.invalidateQueries({ queryKey: [key] })
  }
  invalidateSegmentResults(qc)
  invalidateGearReads(qc)
}

/** Fields that decide where an activity counts; the visibility does for the public ranks of segments. */
const COUNTING_FIELDS = ['exclude_from_stats', 'exclude_from_heatmap', 'visibility'] as const

type CountingFields = Pick<Activity, (typeof COUNTING_FIELDS)[number]>

/** After an edit of an activity: the same, if it changed one of these fields. */
export function invalidateAfterCountingEdit(qc: QueryClient, before: CountingFields, after: CountingFields): void {
  if (COUNTING_FIELDS.some(field => before[field] !== after[field])) invalidateAfterCountingChange(qc)
}

/** The end of `counting_refresh` jobs: an import or a new time zone can end many in a row. */
export const countingRefreshInvalidation = createInvalidationThrottle(invalidateAfterCountingChange)
