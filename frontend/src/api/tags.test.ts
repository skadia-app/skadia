import { afterEach, expect, it, vi } from 'vitest'
import { fetchTagActivities } from './tags'

afterEach(() => vi.restoreAllMocks())

it('takes the activity itself as tagged if the server does not name the recordings', async () => {
  vi.spyOn(globalThis, 'fetch').mockResolvedValue(
    new Response(JSON.stringify([{ id: 'old' }, { id: 'new', tagged_activity_ids: ['part-1', 'part-2'] }])),
  )
  const activities = await fetchTagActivities('tag')
  expect(activities.map(activity => activity.tagged_activity_ids)).toEqual([['old'], ['part-1', 'part-2']])
})
