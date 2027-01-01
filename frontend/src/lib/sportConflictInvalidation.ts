import type { QueryClient } from '@tanstack/react-query'
import { invalidateImportReview } from '@/lib/importReviewInvalidation'
import { ACTIVITY_LIST_QUERY_KEYS, invalidateSegmentResults } from '@/lib/valueCheckInvalidation'

/** Other views that show or count the sport of an activity. */
const SPORT_READER_KEYS = ['activities-search', 'activity-children', 'recording-group', 'sport-type-stats']

/** After an answer to a sport conflict: segment results and all views that show the sport. */
export function invalidateAfterSportAnswer(qc: QueryClient, activityId?: string): void {
  invalidateSportReaders(qc, activityId)
  invalidateSegmentResults(qc)
}

/**
 * The import queue, the lists that show the sport, groups and multisport
 * activities, and the detail of the activity, or of all activities without an id.
 */
export function invalidateSportReaders(qc: QueryClient, activityId?: string): void {
  invalidateImportReview(qc)
  for (const key of [...ACTIVITY_LIST_QUERY_KEYS, ...SPORT_READER_KEYS]) {
    qc.invalidateQueries({ queryKey: [key] })
  }
  qc.invalidateQueries({ queryKey: activityId ? ['activity', activityId] : ['activity'] })
}
