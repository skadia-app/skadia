import type { QueryClient } from '@tanstack/react-query'
import { invalidateGearReads } from '@/lib/queryKeys'
import { ACTIVITY_LIST_QUERY_KEYS, CROSS_ACTIVITY_QUERY_KEYS } from '@/lib/valueCheckInvalidation'

export interface FusionInvalidationScope {
  /** The group that changed. Cached details of its members are included. */
  recordingGroupId?: string | null
  /** Activities whose data changed: the sources and the result of a fusion. */
  activityIds?: string[]
  /** Activities that joined or left a group. Only their detail shows that. */
  regroupedIds?: string[]
}

// The primary recording of a group and the result of a fusion count for the
// others, so lists, statistics and the usage of gear change with them.
const COUNTED_ACTIVITY_KEYS: readonly string[] = [
  'recording-groups',
  'recording-groups-badge',
  'power-curve',
  ...ACTIVITY_LIST_QUERY_KEYS,
  ...CROSS_ACTIVITY_QUERY_KEYS,
]

// Invalidates every React-Query cache that can become stale after a fusion, its
// revert or a change of a recording group. Centralising the key list prevents
// each new call site from missing one — e.g. the recording-group tab bar
// silently showing pre-fusion members until a window-focus refetch.
//
// Add future mutations of fusions and recording groups here rather than inline.
export function invalidateAfterFusion(qc: QueryClient, scope: FusionInvalidationScope): void {
  for (const key of COUNTED_ACTIVITY_KEYS) {
    qc.invalidateQueries({ queryKey: [key] })
  }
  invalidateGearReads(qc)

  const { recordingGroupId } = scope
  if (recordingGroupId) {
    qc.invalidateQueries({ queryKey: ['recording-group', recordingGroupId] })
    qc.invalidateQueries({
      queryKey: ['activity'],
      predicate: ({ state }) =>
        (state.data as { recording_group_id?: string | null } | undefined)?.recording_group_id === recordingGroupId,
    })
  }
  for (const id of scope.regroupedIds ?? []) {
    qc.invalidateQueries({ queryKey: ['activity', id] })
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
