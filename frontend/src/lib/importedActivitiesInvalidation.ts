import type { QueryClient } from '@tanstack/react-query'
import { countingRefreshInvalidation } from '@/lib/countingInvalidation'
import { invalidateImportReview } from '@/lib/importReviewInvalidation'

/**
 * After an import: everything that lists or counts activities, the values of
 * the body it can bring along, and the questions it left for the user. It can
 * also correct the sport of an activity that is already there.
 */
export function invalidateImportedActivities(queryClient: QueryClient) {
  countingRefreshInvalidation.now(queryClient)
  invalidateImportReview(queryClient)
  for (const key of ['activity-track-summary', 'health']) {
    queryClient.invalidateQueries({ queryKey: [key] })
  }
}
