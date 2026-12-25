import { QueryClient } from '@tanstack/react-query'
import { describe, expect, it } from 'vitest'

import type { Activity, GroupTag } from '@/api/types'
import { setActivityDetail } from './activityDetailCache'

const groupTag: GroupTag = { tag_id: 'tag-1', name: 'Tour', activity_id: 'second-device', source: 'recording' }

function written(previous: Partial<Activity> | undefined, updated: Partial<Activity>): Activity | undefined {
  const client = new QueryClient()
  if (previous) client.setQueryData(['activity', 'act-1'], previous)
  setActivityDetail(client, 'act-1', updated as Activity)
  return client.getQueryData(['activity', 'act-1'])
}

describe('setActivityDetail', () => {
  it('keeps the tags of the other recordings if the answer does not tell them', () => {
    expect(written({ title: 'Old', group_tags: [groupTag] }, { title: 'New' })).toEqual({
      title: 'New',
      group_tags: [groupTag],
    })
    expect(written(undefined, { title: 'New' })).toEqual({ title: 'New' })
  })

  it('loads the detail again if the answer does not tell them', () => {
    const client = new QueryClient()
    setActivityDetail(client, 'act-1', { title: 'New' } as Activity)
    expect(client.getQueryState(['activity', 'act-1'])?.isInvalidated).toBe(true)
    setActivityDetail(client, 'act-2', { title: 'New', group_tags: [] as GroupTag[] } as Activity)
    expect(client.getQueryState(['activity', 'act-2'])?.isInvalidated).toBe(false)
  })

  it('takes them from the answer if it has them, also if there are none', () => {
    expect(written({ group_tags: [groupTag] }, { group_tags: [] })).toEqual({ group_tags: [] })
  })
})
