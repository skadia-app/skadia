import { QueryClient } from '@tanstack/react-query'
import { expect, it } from 'vitest'
import { invalidateAfterGearChange } from './gearInvalidation'

function staleAfter(change?: Parameters<typeof invalidateAfterGearChange>[1]): string[] {
  const qc = new QueryClient()
  const keys = [
    ['gear'],
    ['gear-list'],
    ['gear-detail', 'g'],
    ['workshop', 'owner', 1],
    ['workshop', 'other', 1],
    ['activities', 1],
    ['activity', 'written'],
    ['activity', 'other'],
    ['segment-performances', 's'],
    ['segment-leaderboard', 's'],
    ['segments'],
    ['tags'],
  ]
  for (const key of keys) qc.setQueryData(key, {})
  void invalidateAfterGearChange(qc, change)
  return keys.filter(key => qc.getQueryState(key)?.isInvalidated).map(key => key.join('/'))
}

const equipment = ['gear', 'gear-list', 'gear-detail/g']
const segmentLists = ['segment-performances/s', 'segment-leaderboard/s']

it('refreshes equipment, activities and both lists of times on segments', () => {
  expect(staleAfter()).toEqual([
    ...equipment,
    'workshop/owner/1',
    'workshop/other/1',
    'activities/1',
    'activity/written',
    'activity/other',
    ...segmentLists,
  ])
})

it('keeps the activity that was just written and the workshop of another account', () => {
  expect(staleAfter({ writtenActivityId: 'written', workshopKey: ['workshop', 'owner', 1] })).toEqual([
    ...equipment,
    'workshop/owner/1',
    'activities/1',
    'activity/other',
    ...segmentLists,
  ])
})
