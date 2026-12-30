import { QueryClient, QueryObserver } from '@tanstack/react-query'
import { expect, it, vi } from 'vitest'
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

it.each(['segment-leaderboard', 'segment-versions', 'segment-performances'])(
  'refreshes an in-flight first %s request after tag assignment',
  async root => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 300_000 } } })
    const queryKey = [root, 'segment']
    let resolveFirst: (value: string) => void = () => {}
    const first = new Promise<string>(resolve => {
      resolveFirst = resolve
    })
    let calls = 0
    const observer = new QueryObserver(qc, {
      queryKey,
      queryFn: ({ signal }) => {
        calls += 1
        if (calls !== 1) return Promise.resolve('current')
        return new Promise<string>((resolve, reject) => {
          signal.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')), { once: true })
          void first.then(resolve)
        })
      },
    })
    const unsubscribe = observer.subscribe(() => {})
    try {
      expect(calls).toBe(1)
      invalidateAfterTagAssignment(qc)
      resolveFirst('old')
      await vi.waitFor(() => expect(qc.getQueryData(queryKey)).toBe('current'))
      expect(calls).toBe(2)
    } finally {
      unsubscribe()
      qc.clear()
    }
  },
)
