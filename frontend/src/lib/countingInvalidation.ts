import type { QueryClient } from '@tanstack/react-query'
import type { Activity } from '@/api/types'
import { ALL_RECORDS } from '@/api/bestEfforts'
import { COUNTING_AREAS } from '@/lib/ruleCatalog.generated'
import { refreshHeatmapTiles } from '@/lib/heatmapRevision'
import { createInvalidationThrottle } from '@/lib/invalidationThrottle'
import { invalidateGearReads } from '@/lib/queryKeys'
import {
  ACTIVITY_LIST_QUERY_KEYS,
  CROSS_ACTIVITY_QUERY_KEYS,
  invalidateSegmentResults,
  SEGMENT_RESULT_QUERY_KEYS,
} from '@/lib/valueCheckInvalidation'

/** The visited summits and passes, as a list and on the map. */
const SUMMIT_VISIT_KEYS: readonly string[] = ['summit-collection', 'summit-collection-all', 'summit-tile-version']

/** After an enrichment, which creates the visits of an activity again. */
export function invalidateSummitVisits(queryClient: QueryClient): void {
  for (const key of SUMMIT_VISIT_KEYS) queryClient.invalidateQueries({ queryKey: [key] })
}

/**
 * Everything that counts activities: lists, statistics, records, summits,
 * tiles, tags, devices and workouts. Segment results are added by
 * `invalidateSegmentResults`, gear by `invalidateGearReads`. Which activities count changes when one is entered by
 * hand, excluded, deleted, grouped, merged or made the primary recording of its
 * group.
 */
const COUNTED_ACTIVITY_KEYS: readonly string[] = [
  ...ACTIVITY_LIST_QUERY_KEYS,
  ...CROSS_ACTIVITY_QUERY_KEYS.filter(key => !SEGMENT_RESULT_QUERY_KEYS.includes(key)),
  'recording-group',
  'recording-groups',
  'recording-groups-badge',
  'power-curve',
  'running-form',
  'running-form-baseline',
  'activity-best-efforts',
  'best-effort-exclusions',
  'terra-incognita',
  'visited-pois',
  ...SUMMIT_VISIT_KEYS,
  'tags',
  'tag-delete-impact',
  'tag-merge-preview',
  'device',
  'devices',
  'devices-all',
  'devices-recorders',
  'workouts',
  'component-service-intervals',
  'service-intervals',
  'geodata-suggestions',
  // Lists that a deleted activity or its photos must leave.
  'activities-search',
  'activities-for-reprocess',
  'unlocated-activities',
  'map-photos',
  'photo-feed',
  'photo-search',
]

/**
 * After a change of what counts. Call it when the change is saved: results
 * computed on read, such as places on segments, are new at once. The stored
 * ones (training load, segment counts, gear totals) follow with the `counting_refresh` job, whose end
 * invalidates the same list again.
 */
export function invalidateAfterCountingChange(qc: QueryClient, regroupedIds: readonly string[] | 'all' = []): void {
  refreshHeatmapTiles(qc)
  for (const key of COUNTED_ACTIVITY_KEYS) {
    qc.invalidateQueries({ queryKey: [key] })
  }
  invalidateSegmentResults(qc)
  // A leg or secondary recording can gain or lose an inherited exclusion
  // without a change to its own choices.
  qc.invalidateQueries({
    queryKey: ['activity'],
    predicate: ({ state, queryKey }) => {
      // Before a join the cached activity still looks like a standalone one.
      if (regroupedIds === 'all' || regroupedIds.includes(String(queryKey[1]))) return true
      const row = state.data as Activity | undefined
      return !!(row?.parent_id || row?.is_group_secondary || row?.counting_inherited)
    },
  })
  invalidateGearReads(qc)
}

type SportFields = Pick<Activity, 'sport_type' | 'sub_type' | 'is_electric'>
type CountingFields = Pick<Activity, 'counting' | 'visibility'> & Partial<Pick<Activity, 'is_virtual'> & SportFields>

/** Segment results are ranked by sport and can be filtered by subtype and motor. */
const SPORT_FIELDS = ['sport_type', 'sub_type', 'is_electric'] as const satisfies readonly (keyof SportFields)[]

/** The visibility decides whether the activity counts for the places everyone sees on segments. */
export function invalidateAfterCountingEdit(qc: QueryClient, before: CountingFields, after: CountingFields): void {
  if (
    before.visibility !== after.visibility ||
    before.is_virtual !== after.is_virtual ||
    COUNTING_AREAS.some(area => before.counting?.[area] !== after.counting?.[area])
  ) {
    invalidateAfterCountingChange(qc)
  } else if (SPORT_FIELDS.some(field => (before[field] || undefined) !== (after[field] || undefined))) {
    invalidateSegmentResults(qc)
  }
}

/** A category affects ranks across activities, while the records switch also affects the activity itself. */
export function invalidateAfterRecordExclusion(qc: QueryClient, activityId: string, category: string): void {
  if (category === ALL_RECORDS) {
    invalidateAfterCountingChange(qc)
    qc.invalidateQueries({ queryKey: ['activity', activityId] })
    return
  }
  for (const key of ['activity-best-efforts', 'best-effort-exclusions', 'personal-records', 'pr-history']) {
    qc.invalidateQueries({ queryKey: [key] })
  }
}

/** The end of `counting_refresh` jobs: an import or a new time zone can end many in a row. */
// Jobs can include automatic group changes and carry no membership list.
export const countingRefreshInvalidation = createInvalidationThrottle(qc => invalidateAfterCountingChange(qc, 'all'))
