import type { QueryClient } from '@tanstack/react-query'
import { invalidateAfterCountingChange } from '@/lib/countingInvalidation'

export interface FusionInvalidationScope {
  /** The group that changed. Cached details of its members are included. */
  recordingGroupId?: string | null
  /** Activities whose data changed: the sources and the result of a fusion. */
  activityIds?: string[]
  /** Activities that joined or left a group. Only their detail shows that. */
  regroupedIds?: string[] | 'all'
}

/**
 * After a change of the open pairs alone: the fusion queue and the badge that
 * counts them. Ends when a visible queue has been reloaded, also when that failed.
 */
export function invalidateOpenPairs(qc: QueryClient): Promise<void> {
  qc.invalidateQueries({ queryKey: ['recording-groups-badge'] })
  return qc.invalidateQueries({ queryKey: ['fusion-queue'] })
}

// Invalidates every React-Query cache that can become stale after a fusion, its
// revert or a change of a recording group. Centralising the key list prevents
// each new call site from missing one — e.g. the recording-group tab bar
// silently showing pre-fusion members until a window-focus refetch.
//
// Add future mutations of fusions and recording groups here rather than inline.
export function invalidateAfterFusion(qc: QueryClient, scope: FusionInvalidationScope): void {
  // The primary recording of a group and the result of a fusion count for the
  // others.
  invalidateAfterCountingChange(qc, scope.regroupedIds)

  // A revert returns the photos to its sources, which may all be unknown here.
  if (scope.regroupedIds === 'all') qc.invalidateQueries({ queryKey: ['activity-photos'] })

  const { recordingGroupId } = scope
  if (recordingGroupId) {
    qc.invalidateQueries({
      queryKey: ['activity'],
      predicate: ({ state }) =>
        (state.data as { recording_group_id?: string | null } | undefined)?.recording_group_id === recordingGroupId,
    })
  }

  // Per-activity keys used across the detail page. Kept explicit rather than
  // scanning prefixes: React Query has no wildcard at this level, and a typo
  // in a sibling component (e.g. 'activity-stream' vs 'activity-streams')
  // should fail loudly when a reader stops working, not silently via a prefix
  // that never matched.
  const perActivityKeys = [
    'activity',
    'activity-streams',
    'activity-track',
    'activity-photos',
    'activity-sensors',
    'activity-climbs',
    'activity-stops',
    'activity-intervals',
    'activity-track-summary',
    'geo-tags',
    'best-efforts',
    'zone-distribution',
    'enrichment-status',
  ] as const

  for (const id of scope.activityIds ?? []) {
    for (const key of perActivityKeys) {
      qc.invalidateQueries({ queryKey: [key, id] })
    }
  }
}
