import { expect, it } from 'vitest'
import { activeSegmentTab, segmentTabs } from './segmentTabs'

const open = { segment_type: 'standard', visibility: 'public' as const }

it('offers own times to signed-in people and a leaderboard on shared segments', () => {
  expect(segmentTabs(open, true)).toEqual(['mine', 'leaderboard'])
  expect(segmentTabs({ ...open, visibility: 'shared' }, true)).toEqual(['mine', 'leaderboard'])
  expect(segmentTabs(open, false)).toEqual(['leaderboard'])
  expect(segmentTabs({ ...open, visibility: 'private' }, true)).toEqual(['mine'])
  expect(segmentTabs({ ...open, segment_type: 'lift', osm_lift_id: 7 }, true)).toEqual(['mine'])
  expect(segmentTabs({ ...open, segment_type: 'lift' }, true)).toEqual(['mine', 'leaderboard'])
})

it('follows the address, else opens own times unless there are none', () => {
  const both = ['mine', 'leaderboard'] as const
  expect(activeSegmentTab(both, 'leaderboard', true)).toBe('leaderboard')
  expect(activeSegmentTab(both, 'mine', false)).toBe('mine')
  expect(activeSegmentTab(both, 'unknown', true)).toBe('mine')
  expect(activeSegmentTab(both, null, undefined)).toBe('mine')
  expect(activeSegmentTab(both, null, false)).toBe('leaderboard')
  expect(activeSegmentTab(['mine'], 'leaderboard', false)).toBe('mine')
  expect(activeSegmentTab([], null, false)).toBeUndefined()
})
