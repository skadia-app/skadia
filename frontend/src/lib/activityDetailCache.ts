import type { QueryClient } from '@tanstack/react-query'

import type { Activity } from '@/api/types'
import { invalidateValueCheck } from '@/lib/valueCheckInvalidation'

/**
 * The only writer of the cached activity detail (`['activity', id]`).
 *
 * Edit responses (title, tags, sport, visibility, gear, trim, …) replace the
 * cached detail. They change the value check's input, so the value-check
 * reads of the activity are refetched as well. A source-scan guard test keeps
 * every detail-cache write on this path.
 */
export function setActivityDetail(qc: QueryClient, id: string, updated: Activity): void {
  qc.setQueryData(['activity', id], updated)
  invalidateValueCheck(qc, id)
}
