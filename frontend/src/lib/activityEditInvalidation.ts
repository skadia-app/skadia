import type { QueryClient } from '@tanstack/react-query'
import {
  ACTIVITY_LIST_QUERY_KEYS,
  CROSS_ACTIVITY_QUERY_KEYS,
  invalidateAfterDerivedRecompute,
  invalidateValueCheck,
} from '@/lib/valueCheckInvalidation'

function invalidateRoots(qc: QueryClient, roots: Iterable<string>): void {
  for (const root of new Set(roots)) qc.invalidateQueries({ queryKey: [root] })
}

/**
 * After a change of the lift rides of an activity: one was confirmed, rejected
 * or restored, the detection ran again, or their deduction was switched. Their
 * ascent and distance leave or return to every total. The server also checks
 * the totals and applies the rules again, and a multisport activity sums up
 * its legs, so all details are stale.
 */
export function invalidateAfterLiftChange(qc: QueryClient, activityId: string): void {
  for (const key of ['lift-candidates', 'lift-candidates-inspector']) {
    qc.invalidateQueries({ queryKey: [key, activityId] })
  }
  invalidateValueCheck(qc, activityId)
  invalidateAfterDerivedRecompute(qc, activityId)
  invalidateRoots(qc, ['activity', 'activity-children', 'activity-track-summary', ...ACTIVITY_LIST_QUERY_KEYS])
}

/** Views that name an activity by its title, besides the lists and statistics. */
const TITLE_READER_KEYS: readonly string[] = [
  'activity',
  'activity-children',
  'recording-group',
  'activities-search',
  'activities-for-reprocess',
  'unlocated-activities',
  'import-queue',
  'map-photos',
  'photo-feed',
  'photo-search',
]

/** After an activity got a new title. */
export function invalidateAfterTitleChange(qc: QueryClient): void {
  invalidateRoots(qc, [...TITLE_READER_KEYS, ...ACTIVITY_LIST_QUERY_KEYS, ...CROSS_ACTIVITY_QUERY_KEYS])
}
