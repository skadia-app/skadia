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
 *
 * The answers of a trim and of applied edits lack `group_tags`, and so does any
 * if the server could not read them. The known ones stay until the detail is
 * loaded again.
 */
export function setActivityDetail(qc: QueryClient, id: string, updated: Activity): void {
  qc.setQueryData<Activity>(['activity', id], previous =>
    updated.group_tags === undefined && previous?.group_tags
      ? { ...updated, group_tags: previous.group_tags }
      : updated,
  )
  if (updated.group_tags === undefined) qc.invalidateQueries({ queryKey: ['activity', id] })
  invalidateValueCheck(qc, id)
}
