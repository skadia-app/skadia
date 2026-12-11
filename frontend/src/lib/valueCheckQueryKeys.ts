// Query keys of the value check, in one place: the readers, the writers and
// the invalidation sets (`lib/valueCheckInvalidation.ts`) must agree on them.

/** Root of the value-check read of one activity (`[root, activityId]`). */
export const VALUE_CHECK_ROOT = 'activity-value-check'
/** Root of the light status read of one activity (`[root, activityId]`). */
export const VALUE_CHECK_STATUS_ROOT = 'activity-value-check-status'
/**
 * Open value review items on the parts hidden under an activity. A decision on
 * a part changes the list of its parent, group primary or merged activity,
 * which the decision's context does not all name, so the whole set is stale.
 */
export const VALUE_REVIEW_OPEN_PARTS_KEY = 'activity-value-check-open-parts'

export const valueCheckQueryKey = (id: string | undefined) => [VALUE_CHECK_ROOT, id] as const
export const valueCheckStatusQueryKey = (id: string | undefined) => [VALUE_CHECK_STATUS_ROOT, id] as const
export const valueReviewOpenPartsQueryKey = (id: string | undefined) => [VALUE_REVIEW_OPEN_PARTS_KEY, id] as const
export const valueJobQueryKey = (jobId: string | null | undefined) => ['value-job', jobId] as const
export const deviceValueRulesQueryKey = (deviceId: string) => ['device-value-rules', deviceId] as const
