import type { QueryClient } from '@tanstack/react-query'
import { ACTIVITY_LIST_QUERY_KEYS } from '@/lib/valueCheckInvalidation'

/**
 * Everything that shows or depends on which activities carry a tag. The number at a tag is
 * counted on read, one per outing, so any assignment can change it.
 */
const TAG_ASSIGNMENT_KEYS: readonly string[] = [
  ...ACTIVITY_LIST_QUERY_KEYS,
  'tags',
  'tag-delete-impact',
  'tag-merge-preview',
  // The e-bike tag stands for a property of the activity that these filter by.
  'segment-leaderboard',
  'segment-versions',
  'segment-performances',
]

/**
 * After a tag was assigned to or removed from activities, also if the server
 * answered with an error: it saves the change first and then reports what
 * fails in the updates that follow. Pass the activity
 * whose detail was just written to the cache with the server's answer: it is
 * current and is not read again.
 */
export function invalidateAfterTagAssignment(qc: QueryClient, writtenActivityId?: string): void {
  for (const key of TAG_ASSIGNMENT_KEYS) {
    qc.invalidateQueries({ queryKey: [key] })
  }
  qc.invalidateQueries({
    queryKey: ['activity'],
    predicate: query => writtenActivityId === undefined || query.queryKey[1] !== writtenActivityId,
  })
}

/** After a tag itself was changed, merged or deleted: routes and rules refer to it too. */
export function invalidateTagLifecycleQueries(qc: QueryClient): void {
  invalidateAfterTagAssignment(qc)
  for (const key of ['routes', 'route', 'automation-rules', 'rule-preview']) {
    qc.invalidateQueries({ queryKey: [key] })
  }
}
