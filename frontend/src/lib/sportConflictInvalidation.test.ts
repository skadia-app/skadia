import { QueryClient } from '@tanstack/react-query'
import { expect, it } from 'vitest'
import { invalidateAfterSportAnswer } from './sportConflictInvalidation'

it.each([undefined, 'a'])('refreshes lists and segment results after an answer about %s', activityId => {
  const qc = new QueryClient()
  const stale = [
    ['import-queue'],
    ['activities', 1],
    ['activity', 'a'],
    ['segment-leaderboard', 's'],
    ['segment-versions', 's'],
  ]
  for (const key of [...stale, ['settings']]) qc.setQueryData(key, {})
  invalidateAfterSportAnswer(qc, activityId)
  for (const key of stale) expect(qc.getQueryState(key)?.isInvalidated, String(key[0])).toBe(true)
  expect(qc.getQueryState(['settings'])?.isInvalidated).toBe(false)
})
