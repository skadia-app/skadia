import { QueryClient } from '@tanstack/react-query'
import { expect, it } from 'vitest'
import { invalidateAfterTagAssignment, invalidateTagLifecycleQueries } from './tagInvalidation'

function staleAfter(run: (qc: QueryClient) => void): string[] {
  const qc = new QueryClient()
  const keys = [
    ['tags'],
    ['tag-activities', 't'],
    ['tag-delete-impact', 't'],
    ['tag-merge-preview', 't', 'u'],
    ['activities', 1],
    ['activities-infinite', 'x'],
    ['calendar-activities', 1],
    ['activity', 'written'],
    ['activity', 'other'],
    ['activity-streams', 'other'],
    ['routes'],
    ['automation-rules'],
    ['settings'],
    ['segment-leaderboard', 's'],
    ['segment-versions', 's'],
    ['activity-segments', 'other'],
  ]
  for (const key of keys) qc.setQueryData(key, {})
  run(qc)
  return keys.filter(key => qc.getQueryState(key)?.isInvalidated).map(key => key.join('/'))
}

const assignment = [
  'tags',
  'tag-activities/t',
  'tag-delete-impact/t',
  'tag-merge-preview/t/u',
  'activities/1',
  'activities-infinite/x',
  'calendar-activities/1',
]

// The e-bike tag changes what they can be filtered by.
const leaderboards = ['segment-leaderboard/s', 'segment-versions/s']

it('refreshes counts, lists and all details after an assignment', () => {
  expect(staleAfter(qc => invalidateAfterTagAssignment(qc))).toEqual([
    ...assignment,
    'activity/written',
    'activity/other',
    ...leaderboards,
  ])
})

it('keeps the detail that was just written', () => {
  expect(staleAfter(qc => invalidateAfterTagAssignment(qc, 'written'))).toEqual([
    ...assignment,
    'activity/other',
    ...leaderboards,
  ])
})

it('also refreshes what refers to a tag after the tag itself changed', () => {
  expect(staleAfter(invalidateTagLifecycleQueries)).toEqual([
    ...assignment,
    'activity/written',
    'activity/other',
    'routes',
    'automation-rules',
    ...leaderboards,
  ])
})
