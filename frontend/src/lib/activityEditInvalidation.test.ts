import { QueryClient } from '@tanstack/react-query'
import { expect, it } from 'vitest'
import { invalidateAfterLiftChange, invalidateAfterTitleChange } from './activityEditInvalidation'
import { invalidateImportReview } from './importReviewInvalidation'

function expectStale(change: (qc: QueryClient) => void, stale: readonly unknown[][], fresh: readonly unknown[][]) {
  const qc = new QueryClient()
  for (const key of [...stale, ...fresh]) qc.setQueryData(key, {})
  change(qc)
  for (const key of stale) expect(qc.getQueryState(key)?.isInvalidated, String(key)).toBe(true)
  for (const key of fresh) expect(qc.getQueryState(key)?.isInvalidated, String(key)).toBe(false)
}

it('refreshes totals, lists and the parent after a change of the lift rides', () => {
  expectStale(
    qc => invalidateAfterLiftChange(qc, 'a'),
    [
      ['lift-candidates', 'a'],
      ['lift-candidates-inspector', 'a'],
      ['activity', 'a'],
      ['activity', 'parent'],
      ['activity-children', 'parent'],
      ['activity-segments', 'a'],
      ['activity-track-summary', 'x'],
      ['activities', 'x'],
      ['calendar-activities', 'x'],
      ['lifetime-stats', 'x'],
      ['maintenance-alerts'],
    ],
    [['lift-candidates', 'b'], ['activity-streams', 'a'], ['tags']],
  )
})

it('refreshes everything that names an activity after a new title', () => {
  expectStale(
    invalidateAfterTitleChange,
    [['activity', 'a'], ['activities', 'x'], ['activities-search', 'x'], ['personal-records'], ['photo-feed']],
    [['activity-streams', 'a'], ['lift-candidates', 'a'], ['tags']],
  )
})

it('refreshes the import review list together with its counters', () => {
  expectStale(
    invalidateImportReview,
    [['import-queue'], ['import-queue-count'], ['import-queue-ignored-photos']],
    [['activities', 'x']],
  )
})
