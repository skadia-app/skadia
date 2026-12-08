import type { QueryClient } from '@tanstack/react-query'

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

  // Lists show the totals.
  qc.invalidateQueries({ queryKey: ['activities'] })
  qc.invalidateQueries({ queryKey: ['activities-infinite'] })

  if (ctx.groupId) {
    qc.invalidateQueries({ queryKey: ['recording-group', ctx.groupId] })
  }
  // Group candidates read the sibling values, so every member's detail is stale.
  for (const memberId of ctx.memberIds ?? []) {
    if (memberId !== id) qc.invalidateQueries({ queryKey: ['activity', memberId] })
  }

  // Parent totals aggregate the children.
  if (ctx.parentId) {
    qc.invalidateQueries({ queryKey: ['activity', ctx.parentId] })
    qc.invalidateQueries({ queryKey: ['multisport-streams', ctx.parentId] })
  }
}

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
  for (const key of [
    'analytics',
    'gear',
    'yearly-overview',
    'sport-type-stats',
    'streaks',
    'personal-records',
    'segment-performances',
  ]) {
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
